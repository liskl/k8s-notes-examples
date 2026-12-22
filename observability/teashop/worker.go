package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// queueAttributes describe the queue in the messaging conventions of OpenTelemetry.
func queueAttributes(operation string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("messaging.system", "teashop"),
		attribute.String("messaging.destination.name", "orders"),
		attribute.String("messaging.operation.type", operation),
	}
}

// mountWorker opens the queue and starts the one packer that empties it. The function it returns
// closes the queue and waits until the last order is packed.
func mountWorker(mux *http.ServeMux) func() {
	queue := make(chan message, 1000)
	mux.HandleFunc("POST /queue", func(w http.ResponseWriter, r *http.Request) {
		var m message
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case queue <- m:
			w.WriteHeader(http.StatusAccepted)
		default:
			http.Error(w, "the queue is full", http.StatusServiceUnavailable)
		}
	})

	empty := make(chan struct{})
	go func() {
		defer close(empty)
		for m := range queue {
			processOrder(m)
		}
	}()
	return func() { close(queue); <-empty }
}

// processOrder continues the trace that lies in the message. The sending span is the parent, so
// one trace ID covers all four roles. The link names the same span again: it is what remains
// when a consumer takes a batch, and one span would need many parents.
func processOrder(m message) {
	ctx := otel.GetTextMapPropagator().Extract(context.Background(),
		propagation.MapCarrier(m.Headers))
	ctx, span := tracer.Start(ctx, "process orders",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithLinks(trace.LinkFromContext(ctx)),
		trace.WithAttributes(queueAttributes("process")...))
	defer span.End()

	time.Sleep(30 * time.Millisecond) // wrapping paper
	if on("leak") {
		keepReceipt(m.Order, int(level("leak")))
	}
	if on("panic") {
		countTins(m.Order)
	}
	slog.InfoContext(ctx, "order packed", "order", m.Order.ID, "tea", m.Order.Tea)
}

var receipts [][]byte

// keepReceipt is the leak fault: it files a receipt for every order, and nothing ever throws one
// away. Turning the fault off stops the growth. Only a restart gives the memory back.
//
//go:noinline
func keepReceipt(o order, kib int) {
	line := []byte(o.ID + " " + o.Tea + "\n")
	receipts = append(receipts, bytes.Repeat(line, kib*1024/len(line)))
}

// countTins is the panic fault. The map was never made, so the first write ends the process.
//
//go:noinline
func countTins(o order) {
	var packed map[string]int
	packed[o.Tea] += o.Quantity
}
