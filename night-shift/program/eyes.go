package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Eyes asks every signal store through Grafana's data source proxy, with one Viewer token. The
// stores do the arithmetic; what comes back is cut down to a few lines a small model can read.
type Eyes struct {
	Base  string // http://grafana.observability.svc.cluster.local:3000
	Host  string // a Host header, for the lab's door; empty inside the cluster
	Token string
}

func (e *Eyes) get(ctx context.Context, source, path string, q url.Values, out any) error {
	u := fmt.Sprintf("%s/api/datasources/proxy/uid/%s%s?%s", e.Base, source, path, q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Host = e.Host
	req.Header.Set("Authorization", "Bearer "+e.Token)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", source, resp.Status)
	}
	return json.Unmarshal(body, out)
}

type sample struct {
	Labels map[string]string
	Value  float64
}

func (e *Eyes) prom(ctx context.Context, query string) ([]sample, error) {
	var r struct {
		Data struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := e.get(ctx, "prom", "/api/v1/query", url.Values{"query": {query}}, &r); err != nil {
		return nil, err
	}
	var out []sample
	for _, s := range r.Data.Result {
		text, _ := s.Value[1].(string)
		if v, err := strconv.ParseFloat(text, 64); err == nil {
			out = append(out, sample{s.Metric, v})
		}
	}
	return out, nil
}

// alertRows turns firing Prometheus alerts into look rows. The job label is namespace/service, and
// in this lab a service and its Deployment have the same name. Two severities are one trouble.
func (e *Eyes) alertRows(ctx context.Context) ([]Row, error) {
	firing, err := e.prom(ctx, `max by (alertname, job) (ALERTS{alertstate="firing", severity!="none", job!=""})`)
	if err != nil {
		return nil, err
	}
	var rows []Row
	for _, a := range firing {
		ns, name, ok := strings.Cut(a.Labels["job"], "/")
		if !ok {
			continue
		}
		r := Row{Class: "alert", Namespace: ns, Target: "Deployment/" + name, Reason: clean(a.Labels["alertname"]), Detail: "alert firing"}
		r.Fingerprint = fingerprint(r.Class, r.Namespace, r.Target, r.Reason)
		rows = append(rows, r)
	}
	return rows, nil
}

// caseFile is everything the model gets to read about one item: five short parts, each written by
// code. A store that does not answer says so in its part, because silence must not read as health.
func (e *Eyes) caseFile(ctx context.Context, cs kubernetes.Interface, ns, name string) (string, []string) {
	slowest, traces := e.traces(ctx, ns)
	metrics, rates := e.metrics(ctx, ns, name)
	stands, known := state(ctx, cs, ns, name)
	for i := range known {
		f := &known[i]
		f.OnTheWay, f.Slowest = f.Name == name || f.Name == slowest, f.Name == slowest
		f.RateNow, f.RateUsual = rates[f.Name][0], rates[f.Name][1]
	}
	parts := []struct{ title, text string }{
		{"state", stands},
		{"metrics", metrics},
		{"logs", e.logs(ctx, cs, ns, name)},
		{"traces", traces},
		{"profile", e.profiles(ctx, name, slowest)},
	}
	var b strings.Builder
	for _, p := range parts {
		fmt.Fprintf(&b, "%s:\n", p.title)
		for _, line := range strings.Split(strings.TrimSpace(p.text), "\n") {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}
	return b.String(), offers(known)
}

// state says how the Deployment stands, and which rollouts of the namespace are under two hours
// old with what each one changed. Most trouble begins with a change, often a neighbour's.
func state(ctx context.Context, cs kubernetes.Interface, ns, name string) (string, []facts) {
	deps, err := cs.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "could not read: " + clean(err.Error()), nil
	}
	var b strings.Builder
	var known []facts
	for i := range deps.Items {
		d := &deps.Items[i]
		cur, prev, err := revisions(ctx, cs, d)
		if err != nil {
			fmt.Fprintf(&b, "%s: could not read its rollouts: %s\n", d.Name, clean(err.Error()))
		}
		troubles := podTrouble(ctx, cs, d)
		f := facts{Name: d.Name, Allowed: d.Labels[handsLabel] == "allowed", Held: d.Annotations[holdAnnotation] != "", Restart: clean(d.Annotations[restartAnnotation])}
		for _, t := range troubles {
			f.OOMKilled = f.OOMKilled || strings.Contains(t, "OOMKilled")
		}
		if d.Name == name {
			fmt.Fprintf(&b, "%s: ready %d of %d, memory limit %s\n", d.Name, d.Status.ReadyReplicas, *d.Spec.Replicas, memLimit(&d.Spec.Template))
			for _, line := range troubles {
				fmt.Fprintf(&b, "%s: %s\n", d.Name, line)
			}
			if prev == nil && err == nil {
				fmt.Fprintf(&b, "%s: no rollout since it was made\n", d.Name)
			}
		}
		// What people wrote counts for every Deployment of the namespace: the cause may be a neighbour.
		if h := d.Annotations[holdAnnotation]; h != "" {
			fmt.Fprintf(&b, "%s: ON HOLD, a person wrote: %s\n", d.Name, clean(h))
		}
		if f.Restart != "" {
			fmt.Fprintf(&b, "%s: a person wrote that a restart helps with: %s\n", d.Name, f.Restart)
		}
		if cur != nil && prev != nil {
			what, who := diff(&prev.Spec.Template, &cur.Spec.Template)
			f.RolledOut, f.CanUndo = max(time.Since(changedAt(d, cur)), time.Second), who == undoFree || who == undoWithYes
			if d.Name == name || f.RolledOut < recent {
				fmt.Fprintf(&b, "%s: last rollout %s ago changed %s", d.Name, ago(changedAt(d, cur)), what)
				switch who {
				case undoWithYes:
					b.WriteString("; to undo that, the hands ask a person first")
				case undoByPerson:
					b.WriteString("; only a person can undo that")
				}
				b.WriteString("\n")
			}
		}
		known = append(known, f)
	}
	return b.String(), known
}

// changedAt is when the current revision began. An undo brings an old ReplicaSet back, so its own
// age can mislead; the Progressing condition moves with every rollout.
func changedAt(d *appsv1.Deployment, cur *appsv1.ReplicaSet) time.Time {
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.LastUpdateTime.After(cur.CreationTimestamp.Time) {
			return c.LastUpdateTime.Time
		}
	}
	return cur.CreationTimestamp.Time
}

// podTrouble is one line for each different way the Deployment's Pods are broken.
func podTrouble(ctx context.Context, cs kubernetes.Interface, d *appsv1.Deployment) []string {
	pods, err := cs.CoreV1().Pods(d.Namespace).List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(d.Spec.Selector)})
	if err != nil {
		return []string{"could not read Pods"}
	}
	seen := map[string]bool{}
	var out []string
	for i := range pods.Items {
		for _, st := range pods.Items[i].Status.ContainerStatuses {
			r := containerRow(&pods.Items[i], "", st)
			if line := r.Reason + ", " + r.Detail; r.Reason != "" && !seen[line] {
				seen[line] = true
				out = append(out, line)
			}
		}
	}
	return out
}

// revisions returns the ReplicaSets of the current and the previous revision.
func revisions(ctx context.Context, cs kubernetes.Interface, d *appsv1.Deployment) (cur, prev *appsv1.ReplicaSet, err error) {
	list, err := cs.AppsV1().ReplicaSets(d.Namespace).List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(d.Spec.Selector)})
	if err != nil {
		return nil, nil, err
	}
	rss := list.Items
	sort.Slice(rss, func(i, j int) bool {
		return atoi(rss[i].Annotations[revisionAnnotation]) > atoi(rss[j].Annotations[revisionAnnotation])
	})
	if len(rss) > 0 {
		cur = &rss[0]
	}
	if len(rss) > 1 {
		prev = &rss[1]
	}
	return cur, prev, nil
}

// Who may take a rollout back: nobody, since there is nothing to take back, the hands alone, the
// hands after a person's yes, or a person alone.
const (
	undoNothing = iota
	undoFree
	undoWithYes
	undoByPerson
)

// diff names what a rollout changed and who may take it back. An image or a limit the hands may
// change alone; settings need a yes; a second container, a volume, a command or anything else in the
// template is a person's. Of a setting it gives the name only, since a value can be secret.
func diff(before, after *corev1.PodTemplateSpec) (string, int) {
	var out []string
	settings := false
	a, b := before.Spec.Containers[0], after.Spec.Containers[0]
	if a.Image != b.Image {
		out = append(out, fmt.Sprintf("the image from %s to %s", shortImage(a.Image), shortImage(b.Image)))
	}
	if x, y := memLimit(before), memLimit(after); x != y {
		out = append(out, fmt.Sprintf("the memory limit from %s to %s", x, y))
	}
	was := map[string]string{}
	for _, v := range a.Env {
		was[v.Name] = v.Value
	}
	for _, v := range b.Env {
		if old, ok := was[v.Name]; !ok || old != v.Value {
			out, settings = append(out, "the setting "+clean(v.Name)), true
		}
		delete(was, v.Name)
	}
	for k := range was {
		out, settings = append(out, "the setting "+clean(k)+" (removed)"), true
	}
	if x, y := configs(a), configs(b); x != y {
		out, settings = append(out, fmt.Sprintf("the settings it reads, from %s to %s", x, y)), true
	}
	if !equality.Semantic.DeepEqual(theRest(before), theRest(after)) {
		return strings.Join(append(out, "other parts of its Pods"), " and "), undoByPerson
	}
	if len(out) == 0 {
		return "nothing this file can name", undoNothing
	}
	if settings {
		return strings.Join(out, " and "), undoWithYes
	}
	return strings.Join(out, " and "), undoFree
}

// theRest is a Pod template without what diff names one by one, and without what every rollout changes.
func theRest(t *corev1.PodTemplateSpec) *corev1.PodTemplateSpec {
	t = t.DeepCopy()
	delete(t.Labels, "pod-template-hash")
	delete(t.Annotations, "kubectl.kubernetes.io/restartedAt")
	c := &t.Spec.Containers[0]
	c.Image, c.Env, c.EnvFrom, c.Resources = "", nil, nil, corev1.ResourceRequirements{}
	return t
}

// configs names the ConfigMaps and Secrets a container takes its environment from.
func configs(c corev1.Container) string {
	var out []string
	for _, f := range c.EnvFrom {
		if f.ConfigMapRef != nil {
			out = append(out, "ConfigMap "+clean(f.ConfigMapRef.Name))
		}
		if f.SecretRef != nil {
			out = append(out, "Secret "+clean(f.SecretRef.Name))
		}
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, " and ")
}

func memLimit(t *corev1.PodTemplateSpec) string {
	if q, ok := t.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory]; ok {
		return q.String()
	}
	return "none"
}

func shortImage(s string) string {
	s, _, _ = strings.Cut(s, "@")
	return clean(s[strings.LastIndex(s, "/")+1:])
}

func ago(t time.Time) string {
	if d := time.Since(t); d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%d h", int(time.Since(t).Hours()))
}

// metrics compares now with what is usual for every HTTP service of the namespace, and adds the target's
// memory. Usual is the middle value of the last hour without its last ten minutes, so neither the trouble
// itself nor one odd moment decides it. With fewer than ten minutes to look back on there is no usual.
func (e *Eyes) metrics(ctx context.Context, ns, name string) (string, map[string][2]float64) {
	series := `http_server_request_duration_seconds_count{job=~"` + ns + `/.*"`
	rate := `sum by (job) (rate(` + series + `}[2m]))`
	fails := `(100 * sum by (job) (rate(` + series + `,http_response_status_code=~"5.."}[2m])) / ` + rate + `) or 0 * ` + rate
	slow := `1000 * histogram_quantile(0.95, sum by (job, le) (rate(http_server_request_duration_seconds_bucket{job=~"` + ns + `/.*"}[2m])))`
	table, rates := map[string]*[6]string{}, map[string][2]float64{}
	for i, q := range []string{rate, fails, slow, rate, fails, slow} {
		if i > 2 {
			past := "(" + q + ")[50m:1m] offset 10m"
			q = "quantile_over_time(0.5, " + past + ") and count_over_time(" + past + ") >= 10"
		}
		got, err := e.prom(ctx, q)
		if err != nil {
			return "could not read: " + clean(err.Error()), nil
		}
		for _, s := range got {
			row := table[s.Labels["job"]]
			if row == nil {
				row = &[6]string{"?", "?", "?", "?", "?", "?"}
				table[s.Labels["job"]] = row
			}
			row[i] = strconv.FormatFloat(s.Value, 'f', 1, 64)
			if i%3 == 0 { // the two rates
				_, svc, _ := strings.Cut(s.Labels["job"], "/")
				r := rates[svc]
				r[i/3] = s.Value
				rates[svc] = r
			}
		}
	}
	var lines []string
	for job, r := range table {
		_, svc, _ := strings.Cut(job, "/")
		before := "too new to say what is usual"
		if r[5] != "?" {
			before = fmt.Sprintf("usually %s requests/s, %s%% errors, p95 %s ms", r[3], r[4], r[5])
		}
		lines = append(lines, fmt.Sprintf("%s: now %s requests/s, %s%% errors, p95 %s ms; %s", clean(svc), r[0], r[1], r[2], before))
	}
	sort.Strings(lines)
	mem, err := e.prom(ctx, fmt.Sprintf(`max_over_time(sum by (k8s_deployment_name) (container_memory_working_set_bytes{k8s_namespace_name=%q,k8s_deployment_name=%q})[10m:15s]) / 1048576`, ns, name))
	if err == nil && len(mem) > 0 {
		lines = append(lines, fmt.Sprintf("%s: memory at most %.0fMi in the last 10 min", name, mem[0].Value))
	}
	if len(lines) == 0 {
		return "no series for this namespace", nil
	}
	return strings.Join(lines, "\n"), rates
}

// logs groups the error lines of the last 15 minutes by service and message, busiest first, and
// adds the target's Warning Events. Lines that say the same become a count.
func (e *Eyes) logs(ctx context.Context, cs kubernetes.Interface, ns, name string) string {
	var r struct {
		Data struct {
			Result []struct {
				Stream map[string]string `json:"stream"`
				Values [][2]string       `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	now := time.Now()
	q := url.Values{
		"query": {fmt.Sprintf(`{service_namespace=%q} | detected_level=~"error|warn" != "profile push failed" != "fault switched"`, ns)},
		"limit": {"400"},
		"start": {strconv.FormatInt(now.Add(-15*time.Minute).UnixNano(), 10)},
		"end":   {strconv.FormatInt(now.UnixNano(), 10)},
	}
	var lines []string
	if err := e.get(ctx, "loki", "/loki/api/v1/query_range", q, &r); err != nil {
		lines = append(lines, "could not read: "+clean(err.Error()))
	}
	count := map[string]int{}
	for _, s := range r.Data.Result {
		for _, v := range s.Values {
			count[clean(s.Stream["service_name"])+": "+message(v[1])]++
		}
	}
	for i, k := range busiest(count) {
		if i == 5 {
			lines = append(lines, fmt.Sprintf("and %d other messages", len(count)-5))
			break
		}
		lines = append(lines, fmt.Sprintf("%d x %s", count[k], k))
	}
	if evs, err := cs.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "type=Warning"}); err == nil {
		seen := map[string]bool{}
		for i := range evs.Items {
			ev := &evs.Items[i]
			if ofDeployment(ev.InvolvedObject.Name, name) && len(seen) < 5 && now.Sub(eventTime(ev)) < 15*time.Minute && !seen[ev.Reason] {
				seen[ev.Reason] = true
				lines = append(lines, "Event "+clean(ev.Reason)+": "+clean(ev.Message))
			}
		}
	}
	if len(lines) == 0 {
		return "no error lines and no Warning Events in the last 15 min"
	}
	return strings.Join(lines, "\n")
}

// podSuffix is what the controllers add to a Deployment's name for a ReplicaSet and for a Pod.
var podSuffix = regexp.MustCompile(`^(-[a-z0-9]{6,10}(-[a-z0-9]{5})?)?$`)

// ofDeployment says whether an object's name is the Deployment's own or that of one of its Pods.
func ofDeployment(object, deployment string) bool {
	rest, ok := strings.CutPrefix(object, deployment)
	return ok && podSuffix.MatchString(rest)
}

// busiest sorts the keys by their count, then by name, so the same night gives the same page.
func busiest[N int | int64](count map[string]N) []string {
	keys := make([]string, 0, len(count))
	for k := range count {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if a, b := count[keys[i]], count[keys[j]]; a != b {
			return a > b
		}
		return keys[i] < keys[j]
	})
	return keys
}

var ids = regexp.MustCompile(`[0-9a-f]{8,}|[0-9]{4,}`)

// message takes the words out of a JSON log line and drops ids, so that lines that differ only in
// an id count as one.
func message(line string) string {
	var j map[string]any
	if json.Unmarshal([]byte(line), &j) == nil {
		msg, _ := j["msg"].(string)
		var rest []string
		for k, v := range j {
			if s, ok := v.(string); ok && !unread[k] {
				rest = append(rest, k+"="+s)
			}
		}
		sort.Strings(rest)
		line = strings.Join(append([]string{msg}, rest...), " ")
	}
	return clean(ids.ReplaceAllString(line, "#"))
}

// unread are the fields of a log line that never go to the model: they differ on every line, or
// they name a customer.
var unread = map[string]bool{"msg": true, "time": true, "level": true, "trace_id": true, "span_id": true, "order": true, "customer": true, "form": true}

// traces finds the slowest and one failed trace of the last 3 minutes and prints the way from the
// root down its slowest children. An older trace may be from another trouble. It also returns the
// service at the end of the slow way.
func (e *Eyes) traces(ctx context.Context, ns string) (leaf, text string) {
	var lines []string
	for _, ask := range []struct{ what, filter string }{{"slow", "duration > 200ms"}, {"failed", "status = error"}} {
		var found struct {
			Traces []struct {
				ID string `json:"traceID"`
				Ms int    `json:"durationMs"`
			} `json:"traces"`
		}
		now := time.Now()
		q := url.Values{
			"q":     {fmt.Sprintf(`{ resource.service.namespace = %q && %s }`, ns, ask.filter)},
			"limit": {"20"},
			"start": {fmt.Sprint(now.Add(-3 * time.Minute).Unix())},
			"end":   {fmt.Sprint(now.Unix())},
		}
		if err := e.get(ctx, "tempo", "/api/search", q, &found); err != nil {
			lines = append(lines, "could not read: "+clean(err.Error()))
			continue
		}
		if len(found.Traces) == 0 {
			lines = append(lines, "no "+ask.what+" trace in the last 3 min")
			continue
		}
		sort.Slice(found.Traces, func(i, j int) bool { return found.Traces[i].Ms > found.Traces[j].Ms })
		way, last := e.way(ctx, found.Traces[0].ID)
		if ask.what == "slow" {
			leaf = last
		}
		lines = append(lines, "a "+ask.what+" one: "+way)
	}
	return leaf, strings.Join(lines, "\n")
}

type span struct {
	id, parent, service, name string
	ms                        float64
	failed                    bool
}

func (e *Eyes) way(ctx context.Context, id string) (string, string) {
	var t struct {
		Batches []struct {
			Resource struct {
				Attributes []struct {
					Key   string `json:"key"`
					Value struct {
						Text string `json:"stringValue"`
					} `json:"value"`
				} `json:"attributes"`
			} `json:"resource"`
			Scopes []struct {
				Spans []struct {
					Name   string `json:"name"`
					ID     string `json:"spanId"`
					Parent string `json:"parentSpanId"`
					Start  string `json:"startTimeUnixNano"`
					End    string `json:"endTimeUnixNano"`
					Status struct {
						Code any `json:"code"`
					} `json:"status"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"batches"`
	}
	if err := e.get(ctx, "tempo", "/api/traces/"+url.PathEscape(id), nil, &t); err != nil {
		return "could not read: " + clean(err.Error()), ""
	}
	var all []span
	known := map[string]bool{}
	for _, b := range t.Batches {
		service := ""
		for _, a := range b.Resource.Attributes {
			if a.Key == "service.name" {
				service = a.Value.Text
			}
		}
		for _, sc := range b.Scopes {
			for _, s := range sc.Spans {
				from, _ := strconv.ParseFloat(s.Start, 64)
				to, _ := strconv.ParseFloat(s.End, 64)
				code := fmt.Sprint(s.Status.Code)
				all = append(all, span{s.ID, s.Parent, service, s.Name, (to - from) / 1e6, code == "2" || code == "STATUS_CODE_ERROR"})
				known[s.ID] = true
			}
		}
	}
	kids := map[string][]span{}
	for _, s := range all {
		if !known[s.parent] {
			s.parent = ""
		}
		kids[s.parent] = append(kids[s.parent], s)
	}
	var out []string
	last, at := "", ""
	for len(kids[at]) > 0 && len(out) < 6 {
		k := kids[at]
		sort.Slice(k, func(i, j int) bool { return k[i].ms > k[j].ms })
		text := fmt.Sprintf("%s %s %.0f ms", clean(k[0].service), clean(k[0].name), k[0].ms)
		if k[0].failed {
			text += " ERROR"
		}
		out = append(out, text)
		at, last = k[0].id, k[0].service
	}
	return strings.Join(out, " > "), last
}

// profiles names the functions that took the most CPU, for the target and for the service where the
// slow trace ended, now and an hour ago.
func (e *Eyes) profiles(ctx context.Context, name, leaf string) string {
	var lines []string
	for i, svc := range []string{name, leaf} {
		if svc == "" || i == 1 && svc == name {
			continue
		}
		now, err := e.top(ctx, svc, "now-5m", "now")
		if err != nil {
			lines = append(lines, clean(svc)+": could not read: "+clean(err.Error()))
			continue
		}
		before, err := e.top(ctx, svc, "now-65m", "now-60m")
		if err != nil {
			before = "could not read"
		}
		lines = append(lines, fmt.Sprintf("%s CPU now: %s; an hour ago: %s", clean(svc), now, before))
	}
	return strings.Join(lines, "\n")
}

// top reads Pyroscope's flame graph. A level is a list of four numbers a bar: offset, total, self,
// and the index of the function's name. Runtime and library frames say little here, so only the
// program's own functions are named.
func (e *Eyes) top(ctx context.Context, svc, from, to string) (string, error) {
	var f struct {
		Flame struct {
			Names  []string  `json:"names"`
			Levels [][]int64 `json:"levels"`
			Ticks  int64     `json:"numTicks"`
		} `json:"flamebearer"`
	}
	q := url.Values{
		"query":     {fmt.Sprintf(`process_cpu:cpu:nanoseconds:cpu:nanoseconds{service_name=%q}`, svc)},
		"from":      {from},
		"until":     {to},
		"max-nodes": {"512"},
	}
	if err := e.get(ctx, "pyroscope", "/pyroscope/render", q, &f); err != nil {
		return "", err
	}
	if f.Flame.Ticks == 0 {
		return "no profile", nil
	}
	total := map[string]int64{}
	for _, level := range f.Flame.Levels {
		for i := 0; i+3 < len(level); i += 4 {
			if n := f.Flame.Names[level[i+3]]; strings.HasPrefix(n, "main.") && level[i+1] > total[n] {
				total[n] = level[i+1]
			}
		}
	}
	var out []string
	for i, n := range busiest(total) {
		if i == 4 {
			break
		}
		out = append(out, fmt.Sprintf("%s %.0f%%", clean(n), 100*float64(total[n])/float64(f.Flame.Ticks)))
	}
	if len(out) == 0 {
		return "none of its own functions stands out", nil
	}
	return strings.Join(out, ", "), nil
}
