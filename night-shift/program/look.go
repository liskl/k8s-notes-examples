package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// maxRows is the cap on what a person is shown. The board files and proves from every row.
const maxRows = 15

// Row is one finding. The fingerprint names the trouble, not the instance: the owning workload,
// the class and the reason. Pod names, UIDs, restart counts and event counts stay out of it.
type Row struct {
	Class       string // node, workload, pod, job, pvc, pdb, event
	Namespace   string
	Target      string // kind/name of the object the fix acts on
	Reason      string
	Detail      string
	Fingerprint string
}

var digits = regexp.MustCompile(`[0-9]+`)

// fingerprint hashes class, namespace, target and reason. The reason is normalised (digits out),
// so a counter in the reason text does not make a new item.
func fingerprint(class, ns, target, reason string) string {
	h := sha256.Sum256([]byte(strings.Join([]string{class, ns, target, digits.ReplaceAllString(reason, "N")}, "|")))
	return hex.EncodeToString(h[:6])
}

// ownerTarget walks a Pod to the object the fix acts on: a ReplicaSet to its Deployment (the
// pod-template-hash suffix goes), a StatefulSet, DaemonSet or Job by name, a bare Pod by its name.
func ownerTarget(p *corev1.Pod) string {
	for _, o := range p.OwnerReferences {
		switch o.Kind {
		case "ReplicaSet":
			if i := strings.LastIndex(o.Name, "-"); i > 0 {
				return "Deployment/" + o.Name[:i]
			}
			return "ReplicaSet/" + o.Name
		case "StatefulSet", "DaemonSet", "Job":
			return o.Kind + "/" + o.Name
		}
	}
	return "Pod/" + p.Name
}

// containerRow reads one container. A waiting reason wins. A container that has restarted and
// whose last exit is kept is a crash loop, running or waiting: the state flips between Waiting
// and Running on each restart, so reading only one of the two makes the row come and go.
func containerRow(p *corev1.Pod, target string, st corev1.ContainerStatus) Row {
	base := Row{Class: "pod", Namespace: p.Namespace, Target: target}
	last := ""
	if t := st.LastTerminationState.Terminated; t != nil {
		last = t.Reason
	}
	if t := st.State.Terminated; t != nil && t.Reason == "OOMKilled" {
		last = "OOMKilled"
	}
	// ErrImagePull and ImagePullBackOff are one trouble: the first is the first try, the second
	// the back-off after it. One reason keeps one fingerprint and one item.
	if w := st.State.Waiting; w != nil && (w.Reason == "ImagePullBackOff" || w.Reason == "ErrImagePull") {
		base.Reason, base.Detail = "ImagePullBackOff", clean(w.Message)
		return base
	}
	if st.RestartCount > 0 && last != "" {
		if last == "OOMKilled" {
			base.Reason = "OOMKilled"
			base.Detail = fmt.Sprintf("container %s, restarts %d", st.Name, st.RestartCount)
			return base
		}
		base.Reason = "CrashLoopBackOff"
		base.Detail = fmt.Sprintf("container %s, last %s, restarts %d", st.Name, last, st.RestartCount)
		return base
	}
	if w := st.State.Waiting; w != nil && w.Reason == "CrashLoopBackOff" {
		base.Reason, base.Detail = "CrashLoopBackOff", clean(w.Message)
	}
	return base
}

// sweep is the one look. It reads Pods, Deployments, Jobs, PVCs, Nodes, PDBs and Warning Events
// across all namespaces and returns a row for each trouble, worst first.
func sweep(ctx context.Context, cs kubernetes.Interface, now time.Time) ([]Row, error) {
	var rows []Row
	add := func(r Row) {
		if r.Reason == "" {
			return
		}
		r.Reason = clean(r.Reason)
		r.Fingerprint = fingerprint(r.Class, r.Namespace, r.Target, r.Reason)
		rows = append(rows, r)
	}

	pods, err := cs.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		target := ownerTarget(p)
		if p.Status.Phase == corev1.PodPending {
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == "Unschedulable" {
					add(Row{Class: "pod", Namespace: p.Namespace, Target: target, Reason: "Unschedulable", Detail: clean(c.Message)})
				}
			}
		}
		for _, st := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
			add(containerRow(p, target, st))
		}
	}

	deps, err := cs.AppsV1().Deployments(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for i := range deps.Items {
		d := &deps.Items[i]
		for _, c := range d.Status.Conditions {
			if c.Type == appsv1.DeploymentProgressing && c.Reason == "ProgressDeadlineExceeded" {
				add(Row{Class: "workload", Namespace: d.Namespace, Target: "Deployment/" + d.Name, Reason: "ProgressDeadlineExceeded", Detail: clean(c.Message)})
			}
			// Unready pods show once, on the workload, instead of once per pod.
			if c.Type == appsv1.DeploymentAvailable && c.Status == corev1.ConditionFalse {
				add(Row{Class: "workload", Namespace: d.Namespace, Target: "Deployment/" + d.Name, Reason: "Unavailable", Detail: clean(c.Message)})
			}
		}
	}

	jobs, err := cs.BatchV1().Jobs(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for i := range jobs.Items {
		j := &jobs.Items[i]
		for _, c := range j.Status.Conditions {
			if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
				add(Row{Class: "job", Namespace: j.Namespace, Target: "Job/" + j.Name, Reason: c.Reason, Detail: clean(c.Message)})
			}
		}
	}

	pvcs, err := cs.CoreV1().PersistentVolumeClaims(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for i := range pvcs.Items {
		v := &pvcs.Items[i]
		if v.Status.Phase == corev1.ClaimPending && now.Sub(v.CreationTimestamp.Time) > 2*time.Minute {
			add(Row{Class: "pvc", Namespace: v.Namespace, Target: "PersistentVolumeClaim/" + v.Name, Reason: "Pending", Detail: "class " + storageClass(v.Spec.StorageClassName)})
		}
	}

	nodes, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue {
				add(Row{Class: "node", Target: "Node/" + n.Name, Reason: "NotReady", Detail: clean(c.Message)})
			}
		}
	}

	pdbs, err := cs.PolicyV1().PodDisruptionBudgets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for i := range pdbs.Items {
		b := &pdbs.Items[i]
		// A budget with no disruption left is normal for a one-replica database. The trouble is a
		// budget whose healthy pods are below what it asks for: a rollout or a node cannot drain.
		if b.Status.CurrentHealthy < b.Status.DesiredHealthy {
			add(Row{Class: "pdb", Namespace: b.Namespace, Target: "PodDisruptionBudget/" + b.Name, Reason: "BelowDesiredHealthy", Detail: fmt.Sprintf("healthy %d of %d wanted", b.Status.CurrentHealthy, b.Status.DesiredHealthy)})
		}
	}

	evs, err := cs.CoreV1().Events(metav1.NamespaceAll).List(ctx, metav1.ListOptions{FieldSelector: "type=Warning"})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i := range evs.Items {
		e := &evs.Items[i]
		// Pods are read from their own status above. An event more than an hour old is a diary
		// entry, not a state, and a FailedScheduling from a node that is gone is stale.
		if e.InvolvedObject.Kind == "Pod" || now.Sub(eventTime(e)) > time.Hour {
			continue
		}
		key := e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name
		if seen[e.Reason+key] {
			continue
		}
		seen[e.Reason+key] = true
		add(Row{Class: "event", Namespace: e.Namespace, Target: key, Reason: e.Reason, Detail: clean(e.Message)})
	}

	// A workload that is Unavailable because its pods are broken says so once, with the pod's
	// reason. The Unavailable row stands alone only when no pod row explains it.
	explained := map[string]bool{}
	for _, r := range rows {
		if r.Class == "pod" {
			explained[r.Target] = true
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rank(rows[i]) < rank(rows[j]) })
	var out []Row
	dup := map[string]bool{}
	stated := map[string]bool{}
	for _, r := range rows {
		if r.Class != "event" {
			stated[r.Target+"|"+r.Reason] = true
		}
	}
	for _, r := range rows {
		if r.Reason == "Unavailable" && explained[r.Target] {
			continue
		}
		// An event that repeats a state row already shown adds nothing.
		if r.Class == "event" && stated[r.Target+"|"+r.Reason] {
			continue
		}
		if dup[r.Fingerprint] {
			continue
		}
		dup[r.Fingerprint] = true
		out = append(out, r)
	}
	return out, nil
}

// rank puts node trouble first and events last.
func rank(r Row) int {
	switch r.Class {
	case "node":
		return 0
	case "pod", "job", "pvc", "pdb":
		return 1
	case "workload":
		return 2
	}
	return 3
}

// eventTime is the newest of the event's timestamps.
func eventTime(e *corev1.Event) time.Time {
	if !e.LastTimestamp.IsZero() {
		return e.LastTimestamp.Time
	}
	if !e.EventTime.IsZero() {
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

// clean is the ingest rule for text from the cluster: control characters become spaces, runs of
// whitespace collapse, angle brackets become square ones (so the text cannot close the data block of a case), and
// the text is cut at 90 characters.
func clean(s string) string { return cut(s, 90) }

// cleanLong is clean for a report that a person reads.
func cleanLong(s string) string { return cut(s, 900) }

func cut(s string, most int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '<':
			return '['
		case r == '>':
			return ']'
		case unicode.Is(unicode.Cf, r): // bidi marks and zero width characters hide or reorder text
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "?")), " ")
	if r := []rune(s); len(r) > most {
		s = string(r[:most-3]) + "..."
	}
	return s
}

func storageClass(s *string) string {
	if s == nil {
		return "(default)"
	}
	return *s
}

// render is the look for a person: two lines a finding, never more than maxRows findings.
func render(rows []Row) string {
	if len(rows) == 0 {
		return "nothing is wrong\n"
	}
	left := max(len(rows)-maxRows, 0)
	rows = rows[:len(rows)-left]
	var b strings.Builder
	line := func(class, ns, target, reason, print string) {
		fmt.Fprintf(&b, "%-8s %-13s %-28s %-24s %s\n", class, ns, target, reason, print)
	}
	line("CLASS", "NAMESPACE", "TARGET", "REASON", "FINGERPRINT")
	for _, r := range rows {
		line(r.Class, cmp.Or(r.Namespace, "-"), r.Target, r.Reason, r.Fingerprint)
		fmt.Fprintf(&b, "         %s\n", r.Detail)
	}
	if left > 0 {
		fmt.Fprintf(&b, "and %d more\n", left)
	}
	return b.String()
}
