package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

type order struct {
	ID       string `json:"order"`
	Customer string `json:"customer"`
	Tier     string `json:"tier"`
	Tea      string `json:"tea"`
	Quantity int    `json:"quantity"`
	Cents    int    `json:"cents"`
	TraceID  string `json:"trace_id,omitempty"`
}

// tracedClient adds two things to a call: a client span, and the traceparent header.
var tracedClient = &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}

var ordersTaken, _ = otel.Meter("teashop").Int64Counter("teashop.orders",
	metric.WithUnit("{order}"), metric.WithDescription("Orders taken, by tier and outcome"))

// takeOrder answers POST /order, a form with customer, tier, tea and quantity.
func takeOrder(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	start, o := time.Now(), readOrder(r)
	// A span may carry the customer: it is one record. A metric may not: see labelByCustomer.
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.String("teashop.tier", o.Tier),
		attribute.String("teashop.tea", o.Tea), attribute.String("user.id", o.Customer))
	if id := span.SpanContext().TraceID(); id.IsValid() {
		o.TraceID = id.String()
	}
	if on("log-password") {
		logOrderForm(ctx, r.Form)
	}
	if on("user-label") {
		labelByCustomer(ctx, o.Customer)
	}
	if centsPerTin[o.Tea] == 0 {
		// The customer's mistake. The server span of a 404 stays Unset; a 502 turns it to Error.
		slog.WarnContext(ctx, "no such tea", "order", o.ID, "tea", o.Tea)
		http.Error(w, "no such tea", http.StatusNotFound)
		return
	}

	err := askPricing(ctx, &o)
	if err == nil {
		err = askStock(ctx, o)
	}
	if err == nil {
		err = sendToWorker(ctx, o)
	}

	log := slog.With("order", o.ID, "customer", o.Customer, "tier", o.Tier, "tea", o.Tea,
		"cents", o.Cents, "ms", time.Since(start).Milliseconds())
	if err != nil {
		countOrder(ctx, o, "failed")
		log.ErrorContext(ctx, "order failed", "err", err.Error())
		http.Error(w, "sorry, no tea: "+err.Error(), http.StatusBadGateway)
		return
	}
	countOrder(ctx, o, "placed")
	log.InfoContext(ctx, "order placed")
	reply(w, o)
}

func readOrder(r *http.Request) order {
	o := order{ID: "o-" + rand.Text()[:8], Tier: "standard", Tea: r.FormValue("tea"),
		Customer: r.FormValue("customer")}
	if r.FormValue("tier") == "gold" { // two values, whatever they type: it becomes a label
		o.Tier = "gold"
	}
	if o.Tea == "" {
		o.Tea = "sencha"
	}
	o.Quantity, _ = strconv.Atoi(r.FormValue("quantity"))
	o.Quantity = max(o.Quantity, 1)
	return o
}

func countOrder(ctx context.Context, o order, outcome string) {
	ordersTaken.Add(ctx, 1, metric.WithAttributes(
		attribute.String("teashop.tier", o.Tier), attribute.String("teashop.outcome", outcome)))
}

func askPricing(ctx context.Context, o *order) error {
	client := tracedClient
	if on("drop-header") {
		client = newPricingClient()
	}
	q := url.Values{"tea": {o.Tea}, "tier": {o.Tier}, "quantity": {strconv.Itoa(o.Quantity)}}
	at := env("PRICING_URL", "http://pricing:8080") + "/quote?" + q.Encode()
	return call(ctx, client, "GET", at, nil, o)
}

func askStock(ctx context.Context, o order) error {
	q := url.Values{"tea": {o.Tea}, "quantity": {strconv.Itoa(o.Quantity)}}
	at := env("STOCK_URL", "http://stock:8080") + "/reserve?" + q.Encode()
	return call(ctx, tracedClient, "POST", at, nil, nil)
}

// message is what lies on the queue. A queue has no HTTP headers, so the message brings its
// own, and the trace context travels in them.
type message struct {
	Headers map[string]string `json:"headers"`
	Order   order             `json:"order"`
}

// sendToWorker puts the order on the queue. The worker holds that queue in its memory and takes
// messages by HTTP. It stands in for a broker, so the HTTP call itself is not traced.
func sendToWorker(ctx context.Context, o order) error {
	ctx, span := tracer.Start(ctx, "send orders",
		trace.WithSpanKind(trace.SpanKindProducer), trace.WithAttributes(queueAttributes("send")...))
	defer span.End()
	m := message{Headers: map[string]string{}, Order: o}
	otel.GetTextMapPropagator().Inject(ctx, propagation.MapCarrier(m.Headers))
	at := env("WORKER_URL", "http://worker:8080") + "/queue"
	return failSpan(span, call(ctx, http.DefaultClient, "POST", at, m, nil))
}

// newPricingClient is the drop-header fault. Someone wrote a client of their own for pricing.
// It works, but it sends no traceparent, so pricing starts a trace of its own.
//
//go:noinline
func newPricingClient() *http.Client { return &http.Client{Transport: http.DefaultTransport} }

// logOrderForm is the log-password fault: a debug line that should have named its fields.
//
//go:noinline
func logOrderForm(ctx context.Context, form url.Values) {
	fields := map[string]string{}
	for name := range form {
		fields[name] = form.Get(name)
	}
	slog.InfoContext(ctx, "order form received", "form", fields)
}

// labelByCustomer is the user-label fault. It puts the customer on http.server.request.duration,
// and every customer then costs one series per bucket, plus a sum and a count.
//
//go:noinline
func labelByCustomer(ctx context.Context, customer string) {
	labels, _ := otelhttp.LabelerFromContext(ctx)
	labels.Add(attribute.String("user.id", customer))
}

// call makes one HTTP request, with in as its JSON body and out filled from its JSON answer.
func call(ctx context.Context, client *http.Client, method, at string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, at, bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("%s said %d: %s", req.URL.Hostname(), resp.StatusCode, bytes.TrimSpace(text))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func reply(w http.ResponseWriter, answer any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer) // fails only when the caller has left
}
