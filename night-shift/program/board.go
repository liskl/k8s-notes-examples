package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// The phases a WorkItem can be in. The CRD's CEL rules hold the legal moves between them, so a
// board that writes a wrong move is refused by the apiserver, not by this code.
const (
	PhaseOpen          = "Open"
	PhaseClaimed       = "Claimed"
	PhaseAction        = "Acting"
	PhaseVerifying     = "Verifying"
	PhaseNeedsApproval = "NeedsApproval"
	PhaseDone          = "Done"
	PhaseGaveUp        = "GaveUp"
	PhaseReported      = "Reported" // a person has to read it
	PhaseHeld          = "Held"     // an act took the trouble away, and its cause may still be there
	PhaseCleared       = "Cleared"  // the trouble went away and nobody here can say why
)

// What people write on the things the night shift may work on.
const (
	scopeLabel        = "nightshift.example/scope=lab"
	handsLabel        = "nightshift.example/hands"
	yesAnnotation     = "nightshift.example/approved"
	holdAnnotation    = "nightshift.example/hold"
	restartAnnotation = "nightshift.example/restart-helps"
)

// budgetName is the ConfigMap that counts acts per day and per WorkItem. The board's setup creates
// it and the hands only raise its counters (the fence's budget policy refuses anything else).
// Tests point it at a scratch ConfigMap, so they never spend the lab's day.
var budgetName = "night-shift-budget"

// fenceGVR and fenceName are the object that holds the limits and the switch. The hands read it and
// cannot write it.
var fenceGVR = schema.GroupVersionResource{Group: "board.nightshift.example", Version: "v1alpha1", Resource: "fences"}

const fenceName = "night-shift"

// Item is the WorkItem as the board reads it. Only the fields the board decides on are typed.
type Item struct {
	Name            string
	ResourceVersion string
	Phase           string
	Holder          string
	ClaimGeneration int64
	Episode         int64
	ExpiresAt       time.Time
	TokenHash       string
	Proof           string
	ActedOn         string
	Offers          []string
	Tries           int64
	Raw             *unstructured.Unstructured
}

// proofRecord is what verify stores on the item when the rollout has held for the stable window.
// It names the claim it was taken under and the Deployment generation it proved, so a proof from
// an older claim cannot pass the Done check.
type proofRecord struct {
	ClaimGeneration      int64  `json:"claimGeneration"`
	Deployment           string `json:"deployment"`
	DeploymentGeneration int64  `json:"deploymentGeneration"`
	Verdict              string `json:"verdict"`
	FirstLookedAt        string `json:"firstLookedAt"`
	GrantedAt            string `json:"grantedAt"`
	At                   string `json:"at"`
}

// fileItem writes an Open WorkItem for a look row. The name is class plus fingerprint, so the
// same trouble is the same object. A filing of a trouble whose item is still open is a no-op. If the
// item is Done, Held or Cleared, the filing reopens it: the trouble is back, so the item is too.
// The outcome is "created", "exists" or "reopened".
func fileItem(ctx context.Context, dc dynamic.Interface, r Row) (string, string, error) {
	name := r.Class + "-" + r.Fingerprint
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "board.nightshift.example/v1alpha1",
		"kind":       "WorkItem",
		"metadata":   map[string]any{"name": name, "namespace": boardNamespace},
		"spec": map[string]any{
			"class":       r.Class,
			"reason":      r.Reason,
			"fingerprint": r.Fingerprint,
			"summary":     r.Detail,
			"target": map[string]any{
				"kind":      kindOf(r.Target),
				"name":      nameOf(r.Target),
				"namespace": r.Namespace,
			},
		},
	}}
	_, err := dc.Resource(workItemGVR).Namespace(boardNamespace).Create(ctx, obj, metav1.CreateOptions{})
	if err == nil {
		return name, "created", nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return name, "", err
	}
	it, err := getItem(ctx, dc, name)
	if err != nil {
		return name, "", err
	}
	if it.Phase != PhaseDone && it.Phase != PhaseHeld && it.Phase != PhaseCleared {
		return name, "exists", nil
	}
	if err := reopen(ctx, dc, it); err != nil {
		return name, "", err
	}
	return name, "reopened", nil
}

// reopen moves an ended item back to Open for a trouble that has come back. The proof of the last
// fix goes with it, so the next Done needs a new proof.
func reopen(ctx context.Context, dc dynamic.Interface, it *Item) error {
	st, _ := it.Raw.Object["status"].(map[string]any)
	if st == nil {
		st = map[string]any{}
	}
	st["phase"] = PhaseOpen
	st["episode"] = it.Episode + 1
	for _, k := range []string{"proof", "report", "ending", "actedOn", "tries"} {
		delete(st, k)
	}
	it.Raw.Object["status"] = st
	it.Raw.SetResourceVersion(it.ResourceVersion)
	_, err := dc.Resource(workItemGVR).Namespace(boardNamespace).UpdateStatus(ctx, it.Raw, metav1.UpdateOptions{})
	return err
}

// getItem reads a WorkItem with its resourceVersion, so a later write can be a compare-and-swap.
func getItem(ctx context.Context, dc dynamic.Interface, name string) (*Item, error) {
	u, err := dc.Resource(workItemGVR).Namespace(boardNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return itemFrom(u), nil
}

func itemFrom(u *unstructured.Unstructured) *Item {
	it := &Item{Name: u.GetName(), ResourceVersion: u.GetResourceVersion(), Raw: u}
	st, _, _ := unstructured.NestedMap(u.Object, "status")
	it.Phase, _ = st["phase"].(string)
	it.Holder, _ = st["holder"].(string)
	it.ClaimGeneration = asInt(st["claimGeneration"])
	it.Episode = asInt(st["episode"])
	it.Tries = asInt(st["tries"])
	it.TokenHash, _ = st["tokenHash"].(string)
	it.Proof, _ = st["proof"].(string)
	it.ActedOn, _ = st["actedOn"].(string)
	it.Offers, _, _ = unstructured.NestedStringSlice(u.Object, "status", "offers")
	if s, ok := st["expiresAt"].(string); ok && s != "" {
		it.ExpiresAt, _ = time.Parse(time.RFC3339, s)
	}
	return it
}

func reasonOf(it *Item) string {
	s, _, _ := unstructured.NestedString(it.Raw.Object, "spec", "reason")
	return s
}

func spaceOf(it *Item) string {
	s, _, _ := unstructured.NestedString(it.Raw.Object, "spec", "target", "namespace")
	return s
}

// stampOf names one claim of one item object, for the write and for a person's yes. The UID is in it,
// because a deleted item can come back under the same name with its claims counted from one again, and
// then a yes left on the Deployment would answer a question nobody has read.
func stampOf(it *Item) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s/%d", it.Raw.GetUID(), it.ClaimGeneration)))
	return it.Name + "." + hex.EncodeToString(h[:4])
}

// claimable says whether claim would take the item now.
func claimable(it *Item, now time.Time) bool {
	return it.Phase == PhaseOpen || it.Phase == "" || it.Phase == PhaseClaimed && !now.Before(it.ExpiresAt)
}

// itemByToken finds the item whose current claim was given this token.
func itemByToken(ctx context.Context, dc dynamic.Interface, token string) (*Item, error) {
	list, err := dc.Resource(workItemGVR).Namespace(boardNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for i := range list.Items {
		if it := itemFrom(&list.Items[i]); it.TokenHash == tokenHash(token) {
			return it, nil
		}
	}
	return nil, errors.New("no work item is held with that token; copy the token from open_case")
}

// setPhase writes a phase and some fields as one compare-and-swap on the version that was read.
func setPhase(ctx context.Context, dc dynamic.Interface, it *Item, to string, fields map[string]any) error {
	st, _ := it.Raw.Object["status"].(map[string]any)
	if st == nil {
		st = map[string]any{}
	}
	st["phase"] = to
	for k, v := range fields {
		st[k] = v
	}
	it.Raw.Object["status"] = st
	out, err := dc.Resource(workItemGVR).Namespace(boardNamespace).UpdateStatus(ctx, it.Raw, metav1.UpdateOptions{})
	if err != nil {
		return err
	}
	it.Raw, it.ResourceVersion, it.Phase = out, out.GetResourceVersion(), to
	return nil
}

// newToken is the claimant's secret for one claim: 64 random bits, printed once by claim. It is no
// longer because a small model has to copy it, and no shorter because the item stores its hash, which
// anybody who may read items could search: 64 bits outlast the ten minutes of a claim by far.
func newToken() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// authorize is the check every holder verb makes before it touches the item: the item is in one
// of the phases the verb allows, the token is the one this claim was given, and the claim has not
// expired. The apiserver's compare-and-swap on resourceVersion still guards each write.
func authorize(it *Item, token string, now time.Time, phases ...string) error {
	ok := false
	for _, p := range phases {
		if it.Phase == p {
			ok = true
		}
	}
	if !ok {
		return fmt.Errorf("item %s is %s, not one of %v", it.Name, it.Phase, phases)
	}
	if it.TokenHash == "" || subtle.ConstantTimeCompare([]byte(it.TokenHash), []byte(tokenHash(token))) != 1 {
		return fmt.Errorf("claim lost: the token is not the one held for item %s (generation %d, holder %s)", it.Name, it.ClaimGeneration, it.Holder)
	}
	if !now.Before(it.ExpiresAt) {
		return fmt.Errorf("claim expired at %s; take the item again", it.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return nil
}

// claim moves an Open item to Claimed, or takes over a Claimed item whose claim has expired. An item
// that was acted on belongs to the proof loop. The write carries the resourceVersion that was read: if
// anyone wrote in between, the apiserver answers 409 Conflict and the caller must read again.
// claimGeneration rises by one on every new holder, and the new token's hash replaces the old.
func claim(ctx context.Context, dc dynamic.Interface, name, holder string, ttl time.Duration, now time.Time) (*Item, string, error) {
	it, err := getItem(ctx, dc, name)
	if err != nil {
		return nil, "", err
	}
	switch it.Phase {
	case PhaseOpen, "":
	case PhaseClaimed:
		if now.Before(it.ExpiresAt) {
			return nil, "", fmt.Errorf("held by %s until %s", it.Holder, it.ExpiresAt.Format(time.RFC3339))
		}
	default:
		return nil, "", fmt.Errorf("phase %s cannot be claimed", it.Phase)
	}
	token, err := newToken()
	if err != nil {
		return nil, "", err
	}
	gen := it.ClaimGeneration + 1
	expires := now.Add(ttl).UTC().Format(time.RFC3339)
	st := map[string]any{
		"phase":           PhaseClaimed,
		"holder":          holder,
		"claimGeneration": gen,
		"episode":         it.Episode,
		"expiresAt":       expires,
		"tokenHash":       tokenHash(token),
	}
	// The snapshot of an earlier act stays on the item for the audit. The proof does not: it
	// belonged to the claim that made it.
	if old, _ := it.Raw.Object["status"].(map[string]any); old != nil {
		for _, k := range []string{"snapshot", "tries"} {
			if v, ok := old[k]; ok {
				st[k] = v
			}
		}
	}
	it.Raw.Object["status"] = st
	it.Raw.SetResourceVersion(it.ResourceVersion)
	out, err := dc.Resource(workItemGVR).Namespace(boardNamespace).UpdateStatus(ctx, it.Raw, metav1.UpdateOptions{})
	if err != nil {
		return nil, "", err
	}
	res := &Item{Name: name, ResourceVersion: out.GetResourceVersion(), Phase: PhaseClaimed, Holder: holder, ClaimGeneration: gen, Episode: it.Episode, ExpiresAt: now.Add(ttl), Raw: out}
	return res, token, nil
}

// readFence reads the acts a day and the acts an item may have, and refuses while a person has paused the
// night shift. The policy checks the switch too; this one reads it from the API server and not from a cache.
func readFence(ctx context.Context, dc dynamic.Interface) (dayMax, itemMax int, err error) {
	u, err := dc.Resource(fenceGVR).Namespace(boardNamespace).Get(ctx, fenceName, metav1.GetOptions{})
	if err != nil {
		return 0, 0, err
	}
	spec, _, _ := unstructured.NestedMap(u.Object, "spec")
	if paused, known := spec["paused"].(bool); paused || !known {
		return 0, 0, errors.New("a person has paused the night shift")
	}
	return int(asInt(spec["dayMax"])), int(asInt(spec["itemMax"])), nil
}

// spend counts one act against the day and against the item's day, in the budget ConfigMap. A trouble
// that comes back is the same item, so what returns all night is repaired itemMax times and then
// left to a person. Both counters move with one compare-and-swap, so two hands cannot both take the
// last act. It returns an error once either limit is reached; the act must not happen then.
func spend(ctx context.Context, cs kubernetes.Interface, item string, now time.Time, dayMax, itemMax int) error {
	today := now.UTC().Format("2006-01-02")
	day, itemKey := "day-"+today, "item-"+today+"-"+item
	for attempt := 0; attempt < 20; attempt++ {
		cm, err := cs.CoreV1().ConfigMaps(boardNamespace).Get(ctx, budgetName, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("budget ConfigMap %s: %w (setup creates it)", budgetName, err)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		d, r := atoi(cm.Data[day]), atoi(cm.Data[itemKey])
		if d >= dayMax {
			return fmt.Errorf("daily budget spent (%d of %d)", d, dayMax)
		}
		if r >= itemMax {
			return fmt.Errorf("this item's budget for today is spent (%d of %d)", r, itemMax)
		}
		cm.Data[day] = fmt.Sprint(d + 1)
		cm.Data[itemKey] = fmt.Sprint(r + 1)
		if _, err := cs.CoreV1().ConfigMaps(boardNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err == nil {
			return nil
		} else if !apierrors.IsConflict(err) {
			return err
		}
	}
	return errors.New("budget write kept conflicting")
}

func kindOf(target string) string {
	for i := range target {
		if target[i] == '/' {
			return target[:i]
		}
	}
	return target
}

func nameOf(target string) string {
	for i := range target {
		if target[i] == '/' {
			return target[i+1:]
		}
	}
	return ""
}

func asInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	}
	return 0
}

// atoi reads a counter. A missing or damaged counter counts as zero.
func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}
