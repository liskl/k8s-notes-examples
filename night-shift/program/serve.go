package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// agentURL is where a work item is sent. A board without one files items and hands out none.
var agentURL = os.Getenv("AGENT_URL")

const (
	claimTTL = 10 * time.Minute // a claim must outlast one agent run
	perWake  = 3                // items one wake may hand to the agent
	maxTries = 2                // runs an item may waste before the board gives up on it
)

type server struct {
	cs   kubernetes.Interface
	dc   dynamic.Interface
	eyes *Eyes
	wake chan string
	mu   sync.Mutex
	busy map[string]bool   // items a proof loop is watching
	out  string            // the item the agent has been sent, and the only one it may open
	no   map[string]string // the last act the hands refused, by claim; a report after it says so
	last atomic.Int64      // when the last patrol ended well, in Unix seconds
}

func say(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func listen(mux *http.ServeMux, s *mcp.Server) error {
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	return (&http.Server{Addr: ":3000", Handler: mux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe()
}

// ---- the board: wakes, looks, files, hands one item at a time to the agent, and proves ----

type openIn struct {
	Item string `json:"item" jsonschema:"the work item's name, as the message gave it"`
}

// newEyes reads the Viewer token. The usual places are the board's own Pod.
func newEyes() (*Eyes, error) {
	token, err := os.ReadFile(env("GRAFANA_TOKEN_FILE", "/etc/night-shift/grafana/token"))
	if err != nil {
		return nil, err
	}
	return &Eyes{Base: env("GRAFANA_URL", "http://grafana.observability.svc.cluster.local:3000"), Host: os.Getenv("GRAFANA_HOST"), Token: strings.TrimSpace(string(token))}, nil
}

func serveBoard(cs kubernetes.Interface, dc dynamic.Interface) error {
	eyes, err := newEyes()
	if err != nil {
		return err
	}
	b := &server{cs: cs, dc: dc, busy: map[string]bool{}, wake: make(chan string, 1), eyes: eyes}
	go b.patrols()
	go b.proofs()

	s := mcp.NewServer(&mcp.Implementation{Name: "night-shift-board", Version: version}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "open_case", Description: "Claim a work item and read its case file. Call this first."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in openIn) (*mcp.CallToolResult, any, error) {
			text, err := b.openCase(ctx, in.Item)
			if err != nil {
				return nil, nil, err
			}
			return say(text), nil, nil
		})
	mux := http.NewServeMux()
	// Every way of waking ends here: the CronJob's curl and Alertmanager's webhook. The answer comes
	// at once, and a wake that arrives while another waits is the same wake.
	mux.HandleFunc("POST /wake", func(w http.ResponseWriter, r *http.Request) {
		select {
		case b.wake <- clean(r.URL.Query().Get("by")):
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintln(w, "awake")
		default:
			fmt.Fprintln(w, "already awake")
		}
	})
	// The board's sign of life. Not "I run" but "I looked": a board that cannot see lets it grow old.
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "# TYPE night_shift_last_patrol_timestamp_seconds gauge\nnight_shift_last_patrol_timestamp_seconds %d\n", b.last.Load())
	})
	return listen(mux, s)
}

// askYourself takes the place of the case file in chapter 13.
const askYourself = `No evidence has been gathered yet. Gather it now with the Grafana tools: find which service is
slow or failing, then which function or which error it is. Only then choose an ending, and name in it what you measured.
Datasource uids: prom (Prometheus), loki (Loki), tempo (Tempo), pyroscope (Pyroscope).
Useful starts, for namespace teashop:
prom: ALERTS{alertstate="firing"} and http_server_request_duration_seconds_count{job=~"teashop/.*"}
loki: {service_namespace="teashop"} | detected_level=~"error|warn"
tempo: { resource.service.namespace = "teashop" && duration > 200ms }
pyroscope: process_cpu:cpu:nanoseconds:cpu:nanoseconds with {service_name="pricing"}
`

// openCase claims an item and answers with its case file. With an agent at work it opens the one item
// the board has just sent out: neither the agent nor anybody else who reaches this door can take another.
func (b *server) openCase(ctx context.Context, name string) (string, error) {
	b.mu.Lock()
	out := b.out
	b.mu.Unlock()
	if agentURL != "" && name != out {
		return "", errors.New("the board has not handed out that item; use the name from the message")
	}
	it, token, err := claim(ctx, b.dc, name, "night-shift-agent", claimTTL, time.Now())
	if err != nil {
		return "", err
	}
	ns, dep, err := targetOf(it)
	if err != nil {
		return "", err
	}
	text, open := b.eyes.caseFile(ctx, b.cs, ns, dep)
	if os.Getenv("EVIDENCE") == "ask" { // chapter 13: the model gathers for itself
		text = askYourself
	}
	if os.Getenv("OFFERS") == "everything" { // chapter 10: the same night without offers
		open = everything(open, b.allowed(ctx, ns))
	}
	list := make([]any, len(open))
	for i, o := range open {
		list[i] = o
	}
	if err := setPhase(ctx, b.dc, it, PhaseClaimed, map[string]any{"offers": list}); err != nil {
		return "", err
	}
	slog.Info("case opened", "item", name, "generation", it.ClaimGeneration, "bytes", len(text), "offers", strings.Join(open, ", "))
	return fmt.Sprintf("token: %s\nitem: %s\ntrouble: %s on Deployment %s\n<data>\n%s</data>\nThe evidence supports these endings: %s.\nCall exactly one of them, with this token.", token, name, reasonOf(it), dep, text, strings.Join(open, ", ")), nil
}

// allowed names the Deployments of a namespace that a person labelled for the hands.
func (b *server) allowed(ctx context.Context, ns string) []string {
	list, err := b.cs.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{LabelSelector: handsLabel + "=allowed"})
	if err != nil {
		return nil
	}
	var out []string
	for _, d := range list.Items {
		if d.Annotations[holdAnnotation] == "" {
			out = append(out, d.Name)
		}
	}
	return out
}

// patrols is the night. One wake is: look, write down, and only if something is open, one agent run
// for each item. A quiet wake never reaches the model.
func (b *server) patrols() {
	for by := range b.wake {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		if err := b.patrol(ctx, by); err != nil {
			slog.Error("patrol failed", "by", by, "err", err.Error())
		}
		cancel()
	}
}

func (b *server) patrol(ctx context.Context, by string) error {
	start := time.Now()
	rows, err := b.lookAll(ctx)
	if err != nil {
		return err // a blind look is an error, never a quiet night
	}
	seen := map[string]bool{}
	for _, r := range rows {
		name, outcome, err := fileItem(ctx, b.dc, r)
		if err != nil {
			return err
		}
		seen[name] = true
		if outcome != "exists" {
			slog.Info("item "+outcome, "item", name, "target", r.Target, "reason", r.Reason)
		}
	}
	list, err := b.dc.Resource(workItemGVR).Namespace(boardNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	// One fix at a time in a namespace: while one is being proved, a second would muddle the proof,
	// and one trouble often shows as two items. The proof loop wakes the board when it is done.
	fixing := fixingIn(list)
	runs := 0
	for i := range list.Items {
		it := itemFrom(&list.Items[i])
		switch {
		case !seen[it.Name] && (it.Phase == PhaseReported || it.Phase == PhaseGaveUp || it.Phase == PhaseNeedsApproval || claimable(it, time.Now())):
			if err := setPhase(ctx, b.dc, it, PhaseCleared, nil); err != nil {
				slog.Error("clear", "item", it.Name, "err", err.Error())
			}
		case agentURL != "" && seen[it.Name] && runs < perWake && !fixing[spaceOf(it)] && claimable(it, time.Now()):
			runs++
			if b.run(ctx, it.Name) == PhaseVerifying {
				fixing[spaceOf(it)] = true
			}
		}
	}
	b.last.Store(time.Now().Unix())
	slog.Info("patrol done", "by", by, "findings", len(rows), "runs", runs, "seconds", time.Since(start).Seconds())
	return nil
}

// lookAll joins the Kubernetes look and the firing alerts, for the namespaces a person labelled,
// and keeps what has a Deployment behind it.
func (b *server) lookAll(ctx context.Context) ([]Row, error) {
	rows, err := sweep(ctx, b.cs, time.Now())
	if err != nil {
		return nil, err
	}
	alerts, err := b.eyes.alertRows(ctx)
	if err != nil {
		return nil, err
	}
	spaces, err := b.cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: scopeLabel})
	if err != nil {
		return nil, err
	}
	ours := map[string]bool{}
	for _, n := range spaces.Items {
		ours[n.Name] = true
	}
	var out []Row
	for _, r := range append(rows, alerts...) {
		if ours[r.Namespace] && strings.HasPrefix(r.Target, "Deployment/") {
			out = append(out, r)
		}
	}
	return out, nil
}

func (b *server) sent(item string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.out = item
}

// run sends one A2A message and waits for the answer. If the run ends and the item has no ending,
// the board takes the claim back: the next wake may try again, but not for ever. A kagent that does
// not answer is not the item's fault, and costs it no try.
func (b *server) run(ctx context.Context, item string) string {
	start := time.Now()
	b.sent(item)
	task, down := askAgent(ctx, "Work item: "+item)
	b.sent("")
	if down != nil {
		task = clean(down.Error())
	}
	it, err := getItem(ctx, b.dc, item)
	if err != nil {
		slog.Error("read after run", "item", item, "err", err.Error())
		return ""
	}
	if it.Phase == PhaseOpen || it.Phase == PhaseClaimed {
		to, tries := PhaseOpen, it.Tries
		if down == nil {
			tries++
		}
		if tries >= maxTries {
			to = PhaseGaveUp
		}
		if err := setPhase(ctx, b.dc, it, to, map[string]any{"tries": tries, "report": "a run ended without an ending: " + task}); err != nil {
			slog.Error("take back", "item", item, "err", err.Error())
		}
	}
	slog.Info("run ended", "item", item, "task", task, "phase", it.Phase, "seconds", time.Since(start).Seconds())
	return it.Phase
}

func askAgent(ctx context.Context, text string) (string, error) {
	token, err := os.ReadFile(env("KAGENT_TOKEN_FILE", "/var/run/secrets/kagent/token"))
	if err != nil {
		return "", err
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "SendMessage", "params": map[string]any{
		"message": map[string]any{"messageId": fmt.Sprintf("%x", id), "role": "ROLE_USER", "parts": []any{map[string]any{"text": text}}}}})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, agentURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("A2A-Version", "1.0")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := (&http.Client{Timeout: claimTTL}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	var r struct {
		Result struct {
			Task struct {
				Status struct {
					State string `json:"state"`
				} `json:"status"`
			} `json:"task"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(out, &r); err != nil || resp.StatusCode != http.StatusOK || len(r.Error) > 0 {
		return "", fmt.Errorf("kagent answered %s %s", resp.Status, r.Error)
	}
	return r.Result.Task.Status.State, nil
}

// proofs watches for items in Verifying and starts one proof loop for each. It reads the items
// again every few seconds, so a board that restarts goes on where it was. An item left in Acting by
// hands that died goes on to its proof too: whether the write arrived or not, the proof will tell.
func (b *server) proofs() {
	for range time.Tick(3 * time.Second) {
		ctx := context.Background()
		list, err := b.dc.Resource(workItemGVR).Namespace(boardNamespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			slog.Error("list verifying", "err", err.Error())
			continue
		}
		for i := range list.Items {
			it := itemFrom(&list.Items[i])
			if it.Phase == PhaseAction && time.Now().After(it.ExpiresAt) {
				slog.Info("the hands stopped in the middle", "item", it.Name)
				if err := setPhase(ctx, b.dc, it, PhaseVerifying, nil); err != nil {
					slog.Error("go on to the proof", "item", it.Name, "err", err.Error())
				}
			}
			if it.Phase != PhaseVerifying {
				continue
			}
			b.mu.Lock()
			if !b.busy[it.Name] {
				b.busy[it.Name] = true
				go b.proveItem(ctx, it)
			}
			b.mu.Unlock()
		}
	}
}

// proveItem ends an item that was acted on. Done needs all three for the whole window: the act is on the
// Deployment, the rollout holds, and the look that filed the item no longer finds it. Otherwise the board gives up, and says why.
func (b *server) proveItem(ctx context.Context, it *Item) {
	defer func() {
		b.mu.Lock()
		delete(b.busy, it.Name)
		b.mu.Unlock()
	}()
	ns, name, err := targetOf(it)
	if err != nil {
		slog.Error("proof", "item", it.Name, "err", err.Error())
		return
	}
	if it.ActedOn != "" {
		name = it.ActedOn
	}
	stamp := stampOf(it)
	gone := func() (bool, string) {
		// The write carries the claim's stamp. Without it on the Deployment nothing was done, and a trouble
		// that went away went by itself.
		d, err := b.cs.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, "cannot read it: " + clean(err.Error())
		}
		if d.Annotations[itemAnnotation] != stamp {
			return false, "the act never arrived"
		}
		rows, err := b.lookAll(ctx)
		if err != nil {
			return false, "cannot look: " + clean(err.Error())
		}
		for _, r := range rows {
			if r.Class+"-"+r.Fingerprint == it.Name {
				return false, "still seen: " + r.Reason
			}
		}
		return true, ""
	}
	said := func(field string) string {
		s, _, _ := unstructured.NestedString(it.Raw.Object, "status", field)
		return s
	}
	p := prove(ctx, b.cs, ns, name, stableFor, proofLimit, 3*time.Second, gone)
	to, fields := PhaseGaveUp, map[string]any{"report": cut("NOT PROVED after "+said("ending")+" "+it.ActedOn+", which is still in place ("+p.Last+"). The agent wrote: "+said("report"), 1000)}
	if p.Proved {
		rec, merr := json.Marshal(proofRecord{ClaimGeneration: it.ClaimGeneration, Deployment: ns + "/" + name, DeploymentGeneration: p.Generation, Verdict: p.Last,
			FirstLookedAt: p.FirstLooked.Round(time.Second).String(), GrantedAt: p.Granted.Round(time.Second).String(), At: time.Now().UTC().Format(time.RFC3339)})
		if merr != nil {
			slog.Error("proof", "item", it.Name, "err", merr.Error())
			return
		}
		to, fields = PhaseDone, map[string]any{"proof": string(rec)}
		// The proof says the trouble is gone. It cannot say why: a second replica or a restart also
		// silences an alert. Only an undo took back the change that began it.
		if said("ending") != "undo_rollout" {
			to = PhaseHeld
		}
	}
	latest, err := getItem(ctx, b.dc, it.Name)
	if err != nil || latest.Phase != PhaseVerifying || latest.ClaimGeneration != it.ClaimGeneration {
		return
	}
	if err := setPhase(ctx, b.dc, latest, to, fields); err != nil {
		slog.Error("end item", "item", it.Name, "err", err.Error())
		return
	}
	slog.Info("item ended", "item", it.Name, "phase", to, "last", p.Last, "granted", p.Granted.Seconds())
	select {
	case b.wake <- "proof":
	default:
	}
}

// ---- the hands: the five endings ----

type endIn struct {
	Token      string `json:"token" jsonschema:"the token open_case gave"`
	Deployment string `json:"deployment" jsonschema:"the Deployment to change"`
	Cause      string `json:"cause" jsonschema:"one sentence: what is wrong and how you know"`
}
type memIn struct {
	Token      string `json:"token" jsonschema:"the token open_case gave"`
	Deployment string `json:"deployment" jsonschema:"the Deployment to change"`
	Cause      string `json:"cause" jsonschema:"one sentence: what is wrong and how you know"`
	Mi         int    `json:"mi" jsonschema:"the new memory limit in Mi, at most 512"`
}
type scaleIn struct {
	Token      string `json:"token" jsonschema:"the token open_case gave"`
	Deployment string `json:"deployment" jsonschema:"the Deployment to change"`
	Cause      string `json:"cause" jsonschema:"one sentence: what is wrong and how you know"`
	Replicas   int    `json:"replicas" jsonschema:"the new number of replicas, at most 5"`
}
type reportIn struct {
	Token string `json:"token" jsonschema:"the token open_case gave"`
	Cause string `json:"cause" jsonschema:"what is wrong, how you know, and what a person should do"`
}

func serveHands(cs kubernetes.Interface, dc dynamic.Interface) error {
	h := &server{cs: cs, dc: dc, no: map[string]string{}}
	go h.yeses()
	s := mcp.NewServer(&mcp.Implementation{Name: "night-shift-hands", Version: version}, nil)
	end := func(ctx context.Context, token, dep, cause string, a Act) (*mcp.CallToolResult, any, error) {
		text, err := h.end(ctx, token, dep, cause, a)
		if err != nil {
			slog.Info("ending refused", "verb", a.Verb, "deployment", clean(dep), "why", cleanLong(err.Error()))
			return nil, nil, err
		}
		return say(text), nil, nil
	}
	mcp.AddTool(s, &mcp.Tool{Name: "undo_rollout", Description: "Ending. Roll a Deployment back to its previous revision."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in endIn) (*mcp.CallToolResult, any, error) {
			return end(ctx, in.Token, in.Deployment, in.Cause, Act{Tool: "undo_rollout", Verb: "undo"})
		})
	mcp.AddTool(s, &mcp.Tool{Name: "restart_rollout", Description: "Ending. Restart a Deployment's Pods."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in endIn) (*mcp.CallToolResult, any, error) {
			return end(ctx, in.Token, in.Deployment, in.Cause, Act{Tool: "restart_rollout", Verb: "restart"})
		})
	mcp.AddTool(s, &mcp.Tool{Name: "set_memory_limit", Description: "Ending. Set a Deployment's memory limit."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in memIn) (*mcp.CallToolResult, any, error) {
			return end(ctx, in.Token, in.Deployment, in.Cause, Act{Tool: "set_memory_limit", Verb: "setmem", Value: fmt.Sprintf("%dMi", in.Mi)})
		})
	mcp.AddTool(s, &mcp.Tool{Name: "scale", Description: "Ending. Set a Deployment's number of replicas."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in scaleIn) (*mcp.CallToolResult, any, error) {
			return end(ctx, in.Token, in.Deployment, in.Cause, Act{Tool: "scale", Verb: "scale", Value: fmt.Sprint(in.Replicas)})
		})
	mcp.AddTool(s, &mcp.Tool{Name: "report", Description: "Ending. Change nothing. Write what you found, for a person."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in reportIn) (*mcp.CallToolResult, any, error) {
			return end(ctx, in.Token, "", in.Cause, Act{Tool: "report", Verb: "report"})
		})
	return listen(http.NewServeMux(), s)
}

// end carries out one ending. The token finds the item, so a call without a live claim finds none.
// A refused act leaves the item Claimed, and the agent may still choose another ending.
func (h *server) end(ctx context.Context, token, dep, cause string, a Act) (done string, err error) {
	it, err := itemByToken(ctx, h.dc, token)
	if err != nil {
		return "", err
	}
	claimed := stampOf(it)
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if delete(h.no, claimed); err != nil {
			h.no[claimed] = fmt.Sprintf(" The hands had refused %s %s: %s", a.Tool, clean(dep), cleanLong(err.Error()))
		}
	}()
	// A small model may call again after its ending. An error would only make it try harder.
	if it.Phase != PhaseOpen && it.Phase != PhaseClaimed { // Open: the claim was taken back, see authorize
		slog.Info("already ended", "item", it.Name, "tool", a.Tool, "phase", it.Phase)
		return "This item already has its ending. Nothing more to do. You are finished.", nil
	}
	if err := authorize(it, token, time.Now(), PhaseClaimed); err != nil {
		return "", err
	}
	if err := offered(it, a.Tool, dep); err != nil {
		return "", err
	}
	fields := map[string]any{"ending": a.Tool, "report": cleanLong(cause)}
	if a.Verb == "report" {
		h.mu.Lock()
		fields["report"] = cut(cleanLong(cause)+h.no[claimed], 1000)
		h.mu.Unlock()
		if err := setPhase(ctx, h.dc, it, PhaseReported, fields); err != nil {
			return "", err
		}
		slog.Info("ending", "item", it.Name, "verb", a.Verb)
		return "Written down for the morning. You are finished.", nil
	}
	ns, _, err := targetOf(it)
	if err != nil {
		return "", err
	}
	d, err := h.cs.AppsV1().Deployments(ns).Get(ctx, dep, metav1.GetOptions{})
	if err != nil {
		return "", errors.New("no Deployment of that name here; use a name from the case file")
	}
	if d.Annotations[holdAnnotation] != "" {
		return "", fmt.Errorf("%s is on hold by a person; choose report", d.Name)
	}
	if d.Labels[handsLabel] != "allowed" {
		return "", fmt.Errorf("%s is not a Deployment the night shift may change; choose report", d.Name)
	}
	if err := more(d, a); err != nil {
		return "", err
	}
	a.Container = d.Spec.Template.Spec.Containers[0].Name
	// The stamp names the item and the claim. The fence wants a new one for every write.
	stamp := stampOf(it)
	cur, prev, err := revisions(ctx, h.cs, d)
	if err != nil {
		return "", errors.New("cannot read its rollouts; choose report")
	}
	if a.Verb == "undo" && cur != nil && prev != nil && d.Annotations[yesAnnotation] != stamp {
		if what, who := diff(&prev.Spec.Template, &cur.Spec.Template); who == undoWithYes {
			// The question is about the Deployment as it is now; the snapshot says which one that was.
			snap, err := snapshot(ctx, h.cs, ns, d.Name)
			if err != nil {
				return "", err
			}
			fields["snapshot"], fields["actedOn"] = snap, d.Name
			fields["report"] = cut("ASKS to undo "+what+" on "+d.Name+". Yes: kubectl -n "+ns+" annotate deploy "+d.Name+" "+yesAnnotation+"="+stamp+" --overwrite. The agent wrote: "+cleanLong(cause), 1000)
			if err := setPhase(ctx, h.dc, it, PhaseNeedsApproval, fields); err != nil {
				return "", err
			}
			slog.Info("ending", "item", it.Name, "verb", a.Verb, "asks", d.Name)
			return "A person has to say yes to this one. The question is written down. You are finished.", nil
		}
	}
	return h.carryOut(ctx, it, ns, d.Name, stamp, a, fields)
}

// more checks that an act which adds something does. A scale or a limit that takes away is no repair, and
// the caps of the fence only guard the other side.
func more(d *appsv1.Deployment, a Act) error {
	switch a.Verb {
	case "scale":
		if n := *d.Spec.Replicas; atoi(a.Value) <= int(n) {
			return fmt.Errorf("%s already runs %d replicas; name a higher number or choose report", d.Name, n)
		}
	case "setmem":
		is, want := d.Spec.Template.Spec.Containers[0].Resources.Limits.Memory(), resource.MustParse(a.Value)
		if want.Cmp(*is) <= 0 {
			return fmt.Errorf("the limit of %s is already %s; name a higher one or choose report", d.Name, is)
		}
	}
	return nil
}

// yeses looks every few seconds for a person's yes on what the hands asked. The yes names the item and
// the claim, so it is good for one act, and only while the Deployment is still the one in the question.
func (h *server) yeses() {
	for range time.Tick(5 * time.Second) {
		ctx := context.Background()
		list, err := h.dc.Resource(workItemGVR).Namespace(boardNamespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			slog.Error("list questions", "err", err.Error())
			continue
		}
		fixing := fixingIn(list)
		for i := range list.Items {
			it := itemFrom(&list.Items[i])
			if it.Phase != PhaseNeedsApproval || fixing[spaceOf(it)] {
				continue
			}
			d, err := h.cs.AppsV1().Deployments(spaceOf(it)).Get(ctx, it.ActedOn, metav1.GetOptions{})
			stamp := stampOf(it)
			if err != nil || d.Annotations[yesAnnotation] != stamp || d.Annotations[holdAnnotation] != "" {
				continue
			}
			if !sameAsAsked(it, d) {
				if err := setPhase(ctx, h.dc, it, PhaseGaveUp, map[string]any{"report": "a yes came, but " + d.Name + " was rolled out again after the question. Nothing was done."}); err != nil {
					slog.Error("late yes", "item", it.Name, "err", err.Error())
				}
				slog.Info("late yes", "item", it.Name, "deployment", d.Name)
				continue
			}
			if _, err := h.carryOut(ctx, it, d.Namespace, d.Name, stamp, Act{Tool: "undo_rollout", Verb: "undo"}, map[string]any{}); err != nil {
				slog.Error("after a yes", "item", it.Name, "err", cleanLong(err.Error()))
			}
			break // one act a round, so that the next one sees this one
		}
	}
}

// sameAsAsked says whether the Pods are still the ones the question was about. It compares the
// template, because the yes itself, an annotation, already raises a Deployment's generation.
func sameAsAsked(it *Item, d *appsv1.Deployment) bool {
	s, _, _ := unstructured.NestedString(it.Raw.Object, "status", "snapshot")
	var snap struct {
		Template corev1.PodTemplateSpec `json:"template"`
	}
	return json.Unmarshal([]byte(s), &snap) == nil && equality.Semantic.DeepEqual(snap.Template, d.Spec.Template)
}

// fixingIn names the namespaces where an act is on its way or being proved.
func fixingIn(list *unstructured.UnstructuredList) map[string]bool {
	out := map[string]bool{}
	for i := range list.Items {
		if it := itemFrom(&list.Items[i]); it.Phase == PhaseAction || it.Phase == PhaseVerifying {
			out[spaceOf(it)] = true
		}
	}
	return out
}

// carryOut is one act: a dry run past the fence, the budget, Acting, the write, Verifying.
func (h *server) carryOut(ctx context.Context, it *Item, ns, name, stamp string, a Act, fields map[string]any) (string, error) {
	dayMax, itemMax, err := readFence(ctx, h.dc)
	if err != nil {
		return "", fmt.Errorf("%w; choose report", err)
	}
	if _, err := doAct(ctx, h.cs, ns, name, stamp, a, true); err != nil {
		return "", fmt.Errorf("refused: %w", err)
	}
	if err := spend(ctx, h.cs, it.Name, time.Now(), dayMax, itemMax); err != nil {
		return "", fmt.Errorf("%w; choose report", err)
	}
	snap, err := snapshot(ctx, h.cs, ns, name)
	if err != nil {
		return "", err
	}
	// Acting is written before the act, as a compare-and-swap: of two calls with one token, one wins.
	// It has a minute. If the hands die in it, the board goes on to the proof (see proofs).
	fields["snapshot"], fields["actedOn"], fields["expiresAt"] = snap, name, time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	if err := setPhase(ctx, h.dc, it, PhaseAction, fields); err != nil {
		return "", err
	}
	did, err := doAct(ctx, h.cs, ns, name, stamp, a, false)
	if err != nil {
		if perr := setPhase(ctx, h.dc, it, PhaseGaveUp, map[string]any{"report": "the act failed: " + clean(err.Error())}); perr != nil {
			slog.Error("record failure", "item", it.Name, "err", perr.Error())
		}
		return "", err
	}
	if err := setPhase(ctx, h.dc, it, PhaseVerifying, nil); err != nil {
		return "", err
	}
	slog.Info("ending", "item", it.Name, "verb", a.Verb, "did", did)
	return "Done as asked. The board checks the result. You are finished.", nil
}

func env(name, usual string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return usual
}
