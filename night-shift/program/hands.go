package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// fieldManager names the hands in managedFields and in the audit trail. Every write the hands
// make goes through the same name, so a person can ask the cluster who changed a field.
const fieldManager = "night-shift-hands"

// itemAnnotation names the WorkItem a write is for. The fence's policy requires it on every
// Deployment write, and the pattern there matches the item names.
const itemAnnotation = "nightshift.example/item"

// revisionAnnotation is set by the Deployment controller on each ReplicaSet and on the Deployment.
const revisionAnnotation = "deployment.kubernetes.io/revision"

// Act is one hands verb. The token of the claim and the item are checked before the object is touched.
type Act struct {
	Tool      string // the ending as the model and the offers call it
	Verb      string // restart, undo, scale or setmem
	Container string
	Value     string // replicas or a memory quantity
}

// meta is the metadata every Deployment write carries: the item it acts for.
func meta(item string) map[string]any {
	return map[string]any{"annotations": map[string]any{itemAnnotation: item}}
}

// doAct runs one verb on the item's target. With dry set, the apiserver runs admission and the
// write is not stored: a refusal from the fence shows here before any budget is spent.
func doAct(ctx context.Context, cs kubernetes.Interface, ns, name, item string, a Act, dry bool) (string, error) {
	var dryRun []string
	if dry {
		dryRun = []string{metav1.DryRunAll}
	}
	switch a.Verb {
	case "restart":
		body := map[string]any{
			"metadata": meta(item),
			"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": map[string]any{
				"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339Nano),
			}}}},
		}
		return patchDeployment(ctx, cs, ns, name, types.StrategicMergePatchType, body, dryRun)
	case "scale":
		n, err := strconv.Atoi(a.Value)
		if err != nil {
			return "", err
		}
		return patchDeployment(ctx, cs, ns, name, types.StrategicMergePatchType, map[string]any{"metadata": meta(item), "spec": map[string]any{"replicas": n}}, dryRun)
	case "setmem":
		if _, err := resource.ParseQuantity(a.Value); err != nil {
			return "", err
		}
		return containerPatch(ctx, cs, ns, name, item, a.Container, map[string]any{"resources": map[string]any{"limits": map[string]any{"memory": a.Value}}}, dryRun)
	case "undo":
		return undo(ctx, cs, ns, name, item, dryRun)
	}
	return "", fmt.Errorf("unknown verb %q", a.Verb)
}

// patchDeployment sends one merge or strategic patch under the hands' field manager.
func patchDeployment(ctx context.Context, cs kubernetes.Interface, ns, name string, pt types.PatchType, body map[string]any, dryRun []string) (string, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	d, err := cs.AppsV1().Deployments(ns).Patch(ctx, name, pt, b, metav1.PatchOptions{FieldManager: fieldManager, DryRun: dryRun})
	return describe(d), err
}

// containerPatch is a strategic merge of one container's fields under the hands' field manager.
// It takes over a field that an Update write set (kubectl set image, for one). A server-side apply
// would answer 409 for that field, because Update managers own what they wrote. So a Deployment that a
// GitOps tool owns would be changed too, and changed back: label only what nobody else reconciles.
func containerPatch(ctx context.Context, cs kubernetes.Interface, ns, name, item, container string, fields map[string]any, dryRun []string) (string, error) {
	c := map[string]any{"name": container}
	for k, v := range fields {
		c[k] = v
	}
	body := map[string]any{
		"metadata": meta(item),
		"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{c}}}},
	}
	return patchDeployment(ctx, cs, ns, name, types.StrategicMergePatchType, body, dryRun)
}

// undo rolls the Deployment's template back to the revision before the current one, exactly as
// kubectl rollout undo does: the old ReplicaSet's pod template is copied back, and the
// pod-template-hash label goes with it so the controller computes the same hash again.
func undo(ctx context.Context, cs kubernetes.Interface, ns, name, item string, dryRun []string) (string, error) {
	d, err := cs.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	sel := metav1.FormatLabelSelector(d.Spec.Selector)
	rss, err := cs.AppsV1().ReplicaSets(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return "", err
	}
	var revs []appsv1.ReplicaSet
	for _, rs := range rss.Items {
		if _, err := strconv.Atoi(rs.Annotations[revisionAnnotation]); err == nil {
			revs = append(revs, rs)
		}
	}
	sort.Slice(revs, func(i, j int) bool {
		a, _ := strconv.Atoi(revs[i].Annotations[revisionAnnotation])
		b, _ := strconv.Atoi(revs[j].Annotations[revisionAnnotation])
		return a < b
	})
	if len(revs) < 2 {
		return "", fmt.Errorf("no earlier revision of %s to return to", name)
	}
	prev := revs[len(revs)-2]
	tpl := prev.Spec.Template.DeepCopy()
	delete(tpl.Labels, "pod-template-hash")
	// A JSON patch replaces the whole template. A merge patch would leave behind every setting that the
	// bad rollout added, and call it an undo.
	b, err := json.Marshal([]map[string]any{
		{"op": "replace", "path": "/spec/template", "value": tpl},
		{"op": "add", "path": "/metadata/annotations/nightshift.example~1item", "value": item},
	})
	if err != nil {
		return "", err
	}
	out, err := cs.AppsV1().Deployments(ns).Patch(ctx, name, types.JSONPatchType, b, metav1.PatchOptions{FieldManager: fieldManager, DryRun: dryRun})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s (back to revision %s, template of %s)", describe(out), prev.Annotations[revisionAnnotation], prev.Name), nil
}

// snapshot is the object as the hands found it, written into the item before the first write.
func snapshot(ctx context.Context, cs kubernetes.Interface, ns, name string) (string, error) {
	d, err := cs.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]any{
		"generation": d.Generation,
		"replicas":   d.Spec.Replicas,
		"template":   d.Spec.Template,
		"revision":   d.Annotations[revisionAnnotation],
	})
	return string(b), err
}

// describe is the one line the hands report back.
func describe(d *appsv1.Deployment) string {
	if d == nil {
		return "no object"
	}
	return fmt.Sprintf("Deployment/%s generation=%d", d.Name, d.Generation)
}

// targetOf reads the Deployment an item acts on from its spec.
func targetOf(it *Item) (string, string, error) {
	ns, _, err := unstructured.NestedString(it.Raw.Object, "spec", "target", "namespace")
	if err != nil {
		return "", "", err
	}
	name, _, err := unstructured.NestedString(it.Raw.Object, "spec", "target", "name")
	if err != nil {
		return "", "", err
	}
	if ns == "" || name == "" {
		return "", "", fmt.Errorf("item %s has no target namespace and name", it.Name)
	}
	return ns, name, nil
}
