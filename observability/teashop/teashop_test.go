package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// The tests run the real handlers over real HTTP. Only the exporters differ: they keep what
// they get in memory.
var (
	spans  = tracetest.NewSpanRecorder()
	points = sdkmetric.NewManualReader()
	logs   = &safeBuffer{}
	bought = map[string]bool{} // the trace ID of every order of this process
)

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *safeBuffer) take() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.b.Reset()
	return s.b.String()
}

func TestMain(m *testing.M) {
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(points)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	slog.SetDefault(slog.New(traceIDs{slog.NewJSONHandler(logs, nil)}))
	os.Exit(m.Run())
}

// openShop starts the four roles and returns front's address and a function that waits until
// the worker has packed everything.
func openShop(t *testing.T) (string, func()) {
	t.Helper()
	spans.Reset()
	logs.take()
	for _, f := range faults {
		f.level.Store(0)
	}
	start := func(mux *http.ServeMux) string {
		s := httptest.NewServer(mux)
		t.Cleanup(s.Close)
		return s.URL
	}
	pricing, stock, worker, front := http.NewServeMux(), http.NewServeMux(), http.NewServeMux(), http.NewServeMux()
	handle(pricing, "GET /quote", quote)
	handle(stock, "POST /reserve", reserve)
	finish := mountWorker(worker)
	handle(front, "POST /order", takeOrder)
	t.Setenv("PRICING_URL", start(pricing))
	t.Setenv("STOCK_URL", start(stock))
	t.Setenv("WORKER_URL", start(worker))
	var once sync.Once
	t.Cleanup(func() { once.Do(finish) })
	return start(front), func() { once.Do(finish); time.Sleep(20 * time.Millisecond) }
}

func buy(t *testing.T, shop string, form url.Values) (int, order, time.Duration) {
	t.Helper()
	start := time.Now()
	resp, err := http.PostForm(shop+"/order", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var o order
	_ = json.Unmarshal(body, &o)
	bought[o.TraceID] = true
	return resp.StatusCode, o, time.Since(start)
}

func span(t *testing.T, name string, kind trace.SpanKind) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, s := range spans.Ended() {
		if s.Name() == name && s.SpanKind() == kind {
			return s
		}
	}
	t.Fatalf("no %s span called %q", kind, name)
	return nil
}

func histogram(t *testing.T, name string) metricdata.Histogram[float64] {
	t.Helper()
	var all metricdata.ResourceMetrics
	if err := points.Collect(context.Background(), &all); err != nil {
		t.Fatal(err)
	}
	for _, s := range all.ScopeMetrics {
		for _, m := range s.Metrics {
			if h, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == name {
				return h
			}
		}
	}
	t.Fatalf("no histogram called %s", name)
	return metricdata.Histogram[float64]{}
}

func TestOneOrderIsOneTrace(t *testing.T) {
	shop, packed := openShop(t)
	status, o, _ := buy(t, shop, url.Values{"tier": {"gold"}, "tea": {"assam"}, "customer": {"c-1"}})
	packed()
	if status != 200 || o.Cents != 380 || len(o.TraceID) != 32 {
		t.Fatalf("status %d, order %+v", status, o)
	}
	var names []string
	for _, s := range spans.Ended() {
		names = append(names, s.SpanKind().String()+" "+s.Name())
		if got := s.SpanContext().TraceID().String(); got != o.TraceID {
			t.Errorf("%s is in trace %s, not %s", s.Name(), got, o.TraceID)
		}
	}
	slices.Sort(names)
	want := []string{
		"client GET", "client POST", "consumer process orders", "internal price order",
		"internal reserve tea", "producer send orders",
		"server GET /quote", "server POST /order", "server POST /reserve"}
	if !slices.Equal(names, want) {
		t.Errorf("spans:\n%q\nwant:\n%q", names, want)
	}
	send, process := span(t, "send orders", trace.SpanKindProducer), span(t, "process orders", trace.SpanKindConsumer)
	if process.Parent().SpanID() != send.SpanContext().SpanID() {
		t.Error("the consumer is not a child of the producer")
	}
	if l := process.Links(); len(l) != 1 || l[0].SpanContext.SpanID() != send.SpanContext().SpanID() {
		t.Errorf("the consumer's links: %+v", l)
	}
	for _, line := range strings.Split(strings.TrimSpace(logs.take()), "\n") {
		if !strings.Contains(line, `"trace_id":"`+o.TraceID+`"`) {
			t.Errorf("a line without the trace: %s", line)
		}
	}
}

// The SDK keeps one exemplar a bucket and picks it at random, so no test can ask for the exemplar
// of one certain order. What holds every time: there is one, and it names an order we made.
func TestExemplarCarriesTheTrace(t *testing.T) {
	shop, _ := openShop(t)
	buy(t, shop, nil)
	found := 0
	for _, p := range histogram(t, "http.server.request.duration").DataPoints {
		for _, e := range p.Exemplars {
			found++
			if id := fmt.Sprintf("%x", e.TraceID); !bought[id] {
				t.Errorf("an exemplar names trace %s, which is no order of ours", id)
			}
		}
	}
	if found == 0 {
		t.Error("no exemplar at all")
	}
}

func TestDropHeaderBreaksTheTrace(t *testing.T) {
	shop, _ := openShop(t)
	set(t, "front", "drop-header")
	status, o, _ := buy(t, shop, nil)
	server := span(t, "GET /quote", trace.SpanKindServer)
	if status != 200 || server.SpanContext().TraceID().String() == o.TraceID || server.Parent().IsValid() {
		t.Errorf("status %d; pricing still belongs to front's trace", status)
	}
	if s := span(t, "POST /reserve", trace.SpanKindServer); s.SpanContext().TraceID().String() != o.TraceID {
		t.Error("stock should not be touched by this fault")
	}
}

func TestErrors(t *testing.T) {
	shop, _ := openShop(t)
	set(t, "stock", "errors=2")
	confirmations.Store(0)
	var got []int
	for range 4 {
		status, _, _ := buy(t, shop, nil)
		got = append(got, status)
	}
	if !slices.Equal(got, []int{200, 502, 200, 502}) {
		t.Errorf("statuses %v", got)
	}
	red := map[string]int{}
	for _, s := range spans.Ended() {
		if s.Status().Code == codes.Error {
			red[s.Name()]++
		}
	}
	for _, name := range []string{"reserve tea", "POST /reserve", "POST", "POST /order"} {
		if red[name] != 2 {
			t.Errorf("%d red spans called %q, want 2", red[name], name)
		}
	}
	if out := logs.take(); !strings.Contains(out, `"msg":"order failed"`) || !strings.Contains(out, "supplier did not confirm") {
		t.Error("front did not log the reason")
	}
}

func TestUnknownTeaIsNotOurError(t *testing.T) {
	shop, _ := openShop(t)
	status, _, _ := buy(t, shop, url.Values{"tea": {"coffee"}})
	if s := span(t, "POST /order", trace.SpanKindServer); status != 404 || s.Status().Code != codes.Unset {
		t.Errorf("status %d, span status %v", status, s.Status())
	}
}

func TestSlowHitsGoldOnly(t *testing.T) {
	shop, _ := openShop(t)
	timed := func(tier string) time.Duration {
		best := time.Hour
		for range 3 {
			_, _, took := buy(t, shop, url.Values{"tier": {tier}})
			best = min(best, took)
		}
		return best
	}
	before := timed("gold")
	set(t, "pricing", "slow=20")
	gold, standard := timed("gold"), timed("standard")
	t.Logf("gold %v, gold with the fault %v, standard with the fault %v", before, gold, standard)
	if gold < 10*before || gold < 10*standard {
		t.Error("the slow fault is less than 10 times slower")
	}
}

func TestWaitAndLock(t *testing.T) {
	shop, _ := openShop(t)
	set(t, "stock", "wait=200")
	if _, _, took := buy(t, shop, nil); took < 200*time.Millisecond {
		t.Errorf("wait: only %v", took)
	}
	set(t, "stock", "wait=off")
	set(t, "stock", "lock=100")
	start := time.Now()
	var g sync.WaitGroup
	for range 4 {
		g.Go(func() { takeFromShelf("oolong", 1) })
	}
	g.Wait()
	if took := time.Since(start); took < 400*time.Millisecond {
		t.Errorf("lock: four orders took %v, so they did not queue", took)
	}
}

func TestLeak(t *testing.T) {
	shop, packed := openShop(t)
	set(t, "worker", "leak=64")
	receipts = nil
	for range 3 {
		buy(t, shop, nil)
	}
	packed()
	if len(receipts) != 3 || len(receipts[0]) < 63*1024 {
		t.Errorf("%d receipts kept", len(receipts))
	}
}

func TestLogPassword(t *testing.T) {
	shop, _ := openShop(t)
	form := url.Values{"customer": {"c-1"}, "password": {"made-up-0001"}}
	buy(t, shop, form)
	if strings.Contains(logs.take(), "made-up-0001") {
		t.Error("the password is in the log with the fault off")
	}
	set(t, "front", "log-password")
	buy(t, shop, form)
	if !strings.Contains(logs.take(), `"password":"made-up-0001"`) {
		t.Error("the fault did not log the password")
	}
}

func TestUserLabel(t *testing.T) {
	shop, _ := openShop(t)
	split := func() int {
		n := 0
		for _, p := range histogram(t, "http.server.request.duration").DataPoints {
			if p.Attributes.HasValue(attribute.Key("user.id")) {
				n++
			}
		}
		return n
	}
	before := split() // the metrics are cumulative, so a repeated run starts with old label sets
	buy(t, shop, url.Values{"customer": {"c-1"}})
	if split() != before {
		t.Error("the customer is a label with the fault off")
	}
	set(t, "front", "user-label")
	for i := range 3 {
		buy(t, shop, url.Values{"customer": {fmt.Sprint("c-", before+i)}})
	}
	if split() != before+3 {
		t.Errorf("%d new label sets, want 3", split()-before)
	}
}

func set(t *testing.T, role, item string) {
	t.Helper()
	if err := setFault(role, item); err != nil {
		t.Fatal(err)
	}
}

func TestFaultSwitch(t *testing.T) {
	openShop(t)
	for _, c := range []struct {
		role, item string
		want       int64
		ok         bool
	}{
		{"pricing", "slow", 50, true}, {"pricing", "slow=7", 7, true}, {"pricing", "slow=off", 0, true},
		{"pricing", "slow=on", 50, true}, {"pricing", "slow=-1", 50, false}, {"pricing", "slow=fast", 50, false},
		{"front", "slow", 50, false}, {"pricing", "nope", 0, false},
	} {
		err := setFault(c.role, c.item)
		if (err == nil) != c.ok {
			t.Errorf("%s %s: %v", c.role, c.item, err)
		}
		if faults["slow"].level.Load() != c.want && c.item != "nope" {
			t.Errorf("%s %s: level %d, want %d", c.role, c.item, level("slow"), c.want)
		}
	}
	t.Setenv("FAULTS", "slow=3, leak errors")
	if err := startFaults("stock"); err != nil || level("slow") != 50 || level("errors") != 5 || on("leak") {
		t.Errorf("FAULTS: %v, slow %d, errors %d", err, level("slow"), level("errors"))
	}
	t.Setenv("FAULTS", "slo")
	if startFaults("stock") == nil {
		t.Error("a misspelled FAULTS must stop the role")
	}
}

func TestPager(t *testing.T) {
	openShop(t)
	var out bytes.Buffer
	p := &pager{out: &out, deadman: 3 * time.Minute, seen: time.Now().Add(-time.Minute)}
	post := func(body string) int {
		w := httptest.NewRecorder()
		p.receive(w, httptest.NewRequest("POST", "/alerts", strings.NewReader(body)))
		return w.Code
	}
	lines := func() []string {
		defer out.Reset()
		var short []string
		for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if n := len([]rune(l)); n > 99 {
				t.Errorf("%d characters: %s", n, l)
			}
			short = append(short, l[9:]) // without the clock
		}
		return short
	}
	at := func(d time.Duration) string { return time.Now().Add(-d).Format(time.RFC3339Nano) }

	post(fmt.Sprintf(`{"alerts":[
	 {"status":"firing","labels":{"alertname":"OrdersSlow","severity":"warning","job":"teashop/front"},
	  "annotations":{"summary":"19%% of orders take over 500ms %s"},"startsAt":%q},
	 {"status":"resolved","labels":{"alertname":"OrdersSlow","severity":"critical","job":"teashop/front"},
	  "startsAt":%q,"endsAt":%q}]}`, strings.Repeat("x", 90), at(12*time.Second), at(5*time.Minute), at(time.Minute)))
	got := lines()
	if len(got) != 2 || !strings.HasPrefix(got[0], "FIRING   OrdersSlow warning teashop/front for 12s: 19% of") ||
		got[1] != "RESOLVED OrdersSlow critical teashop/front lasted 4m0s" {
		t.Errorf("%q", got)
	}

	watchdog := `{"alerts":[{"status":"firing","labels":{"alertname":"Watchdog"}}]}`
	post(watchdog)
	p.checkWatchdog(time.Now().Add(2 * time.Minute))
	p.checkWatchdog(time.Now().Add(181 * time.Second))
	p.checkWatchdog(time.Now().Add(200 * time.Second))
	post(watchdog)
	want := []string{"WATCHDOG alive, 1m0s since the last sign",
		"DEADMAN  no Watchdog for 3m1s: the alert pipeline is broken", "WATCHDOG back, 0s since the last sign"}
	if got := lines(); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}

	for _, status := range []int{500, 400} {
		set(t, "pager", fmt.Sprint("answer=", status))
		if code := post(watchdog); code != status {
			t.Errorf("told to answer %d, answered %d", status, code)
		}
	}
	set(t, "pager", "answer=off")
	if got := lines(); got[0] != "REFUSED  /alerts with 500" || got[1] != "REFUSED  /alerts with 400" {
		t.Errorf("%q", got)
	}
	if post("{") != 400 || !strings.HasPrefix(lines()[0], "BAD ") {
		t.Error("a broken body must be refused")
	}

	set(t, "pager", "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	p.receive(httptest.NewRecorder(), httptest.NewRequest("POST", "/alerts", nil).WithContext(ctx))
	if got := lines(); got[0] != "HUNG     /alerts, the caller left after 0s" {
		t.Errorf("%q", got)
	}
}

// The panic fault ends the process, so the test calls the function and catches it here.
func TestPanic(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("countTins did not panic")
		}
	}()
	countTins(order{Tea: "oolong", Quantity: 1})
}

// Each order opens a connection of its own, and brings the Host header it was told to.
func TestLoad(t *testing.T) {
	var mu sync.Mutex
	from, hosts := map[string]bool{}, map[string]int{}
	shop := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		from[r.RemoteAddr] = true
		hosts[r.Host+" "+r.FormValue("tier")]++
	}))
	defer shop.Close()
	err := runLoad(context.Background(), []string{"-target", shop.URL, "-host", "teashop.localhost",
		"-rate", "500", "-gold", "1", "-count", "20"})
	if err != nil {
		t.Fatal(err)
	}
	if len(from) != 20 || hosts["teashop.localhost gold"] != 20 {
		t.Errorf("%d connections, hosts %v", len(from), hosts)
	}
}
