package main

import (
	"context"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// verdict is one reading of a Deployment and its pods. Healthy means the rollout is finished,
// on the current revision, with every replica Ready and no container restarted since the
// reading before it.
type verdict struct {
	Healthy bool
	Why     string
}

// judge reads the object once. It does not look at the Available condition alone: Available is
// true on the old revision during a rollout, and a Deployment with a broken new revision keeps
// its old pods (maxUnavailable), so the condition is true while the rollout is not done.
func judge(d *appsv1.Deployment, rsCurrent *appsv1.ReplicaSet, pods []corev1.Pod, prevRestarts map[string]int32) verdict {
	if d.Status.ObservedGeneration < d.Generation {
		return verdict{false, "controller has not observed the new generation"}
	}
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	if d.Status.UpdatedReplicas != want {
		return verdict{false, fmt.Sprintf("updated %d of %d", d.Status.UpdatedReplicas, want)}
	}
	if d.Status.AvailableReplicas != want || d.Status.ReadyReplicas != want {
		return verdict{false, fmt.Sprintf("available %d, ready %d of %d", d.Status.AvailableReplicas, d.Status.ReadyReplicas, want)}
	}
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Reason != "NewReplicaSetAvailable" {
			return verdict{false, "Progressing reason " + c.Reason}
		}
	}
	if rsCurrent == nil {
		return verdict{false, "no ReplicaSet for the current revision"}
	}
	hash := rsCurrent.Labels["pod-template-hash"]
	restarted := ""
	for i := range pods {
		p := &pods[i]
		if p.DeletionTimestamp != nil {
			return verdict{false, "pod " + p.Name + " is still going away"}
		}
		if p.Labels["pod-template-hash"] != hash {
			return verdict{false, "pod " + p.Name + " is on an old revision"}
		}
		for _, st := range p.Status.ContainerStatuses {
			if old, ok := prevRestarts[p.Name+"/"+st.Name]; ok && st.RestartCount > old {
				restarted = p.Name
			}
		}
	}
	if restarted != "" {
		return verdict{false, "container restarted in " + restarted}
	}
	return verdict{true, "rollout finished on revision " + rsCurrent.Annotations[revisionAnnotation]}
}

// restartCounts records every container's restart count, keyed by pod and container.
func restartCounts(pods []corev1.Pod) map[string]int32 {
	m := map[string]int32{}
	for _, p := range pods {
		for _, st := range p.Status.ContainerStatuses {
			m[p.Name+"/"+st.Name] = st.RestartCount
		}
	}
	return m
}

// current finds the ReplicaSet of the Deployment's current revision.
func current(ctx context.Context, cs kubernetes.Interface, d *appsv1.Deployment) (*appsv1.ReplicaSet, []corev1.Pod, error) {
	rss, err := cs.AppsV1().ReplicaSets(d.Namespace).List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(d.Spec.Selector)})
	if err != nil {
		return nil, nil, err
	}
	var rs *appsv1.ReplicaSet
	for i := range rss.Items {
		if rss.Items[i].Annotations[revisionAnnotation] == d.Annotations[revisionAnnotation] {
			rs = &rss.Items[i]
		}
	}
	pods, err := cs.CoreV1().Pods(d.Namespace).List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(d.Spec.Selector)})
	if err != nil {
		return nil, nil, err
	}
	return rs, pods.Items, nil
}

// How long a fix must hold, and how long the board waits for it. The window is longer than the
// alert's own minute and than the slowest crash the lab seeds, 40 s after the start.
const (
	stableFor  = 75 * time.Second
	proofLimit = 6 * time.Minute
)

// prove watches a Deployment until it has been healthy for stableFor in a row, or until limit.
// It returns the time the rollout first looked finished (what a single Available check reports),
// and the time the proof was granted.
type proof struct {
	Proved      bool
	FirstLooked time.Duration
	Granted     time.Duration
	Generation  int64 // the Deployment generation the proof is about
	Last        string
}

func prove(ctx context.Context, cs kubernetes.Interface, ns, name string, stable, limit, every time.Duration, gone func() (bool, string)) proof {
	start := time.Now()
	var healthySince time.Time
	var p proof
	prev := map[string]int32{}
	for time.Since(start) < limit {
		// A read that fails is not a verdict: nothing is healthy, and the loop looks again.
		d, err := cs.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		var rs *appsv1.ReplicaSet
		var pods []corev1.Pod
		if err == nil {
			rs, pods, err = current(ctx, cs, d)
		}
		v := verdict{false, "could not read it"}
		if err == nil {
			v = judge(d, rs, pods, prev)
			prev = restartCounts(pods)
		} else {
			v.Why = "could not read it: " + clean(err.Error())
		}
		if v.Healthy && gone != nil {
			if ok, why := gone(); !ok {
				v = verdict{false, why}
			}
		}
		p.Last = v.Why
		if v.Healthy && p.FirstLooked == 0 {
			p.FirstLooked = time.Since(start)
		}
		if v.Healthy {
			if healthySince.IsZero() {
				healthySince = time.Now()
			}
			if time.Since(healthySince) >= stable {
				p.Proved = true
				p.Generation = d.Generation
				p.Granted = time.Since(start)
				return p
			}
		} else {
			healthySince = time.Time{}
		}
		time.Sleep(every)
	}
	return p
}
