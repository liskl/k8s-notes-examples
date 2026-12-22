package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// reserve answers POST /reserve?tea=sencha&quantity=2.
func reserve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tea := r.FormValue("tea")
	quantity, _ := strconv.Atoi(r.FormValue("quantity"))
	left, err := reserveTea(ctx, tea, quantity)
	if err != nil {
		slog.ErrorContext(ctx, "reservation failed", "tea", tea, "err", err.Error())
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "tea reserved", "tea", tea, "left", left)
	reply(w, map[string]int{"left": left})
}

//go:noinline
func reserveTea(ctx context.Context, tea string, quantity int) (int, error) {
	_, span := tracer.Start(ctx, "reserve tea",
		trace.WithAttributes(attribute.String("teashop.tea", tea)))
	defer span.End()

	if on("wait") {
		waitForWarehouse(time.Duration(level("wait")) * time.Millisecond)
	}
	if every := level("errors"); every > 0 {
		if err := confirmWithSupplier(every); err != nil {
			return 0, failSpan(span, err)
		}
	}
	return takeFromShelf(tea, quantity), nil
}

// failSpan marks a span as failed and hands the error on. A nil error changes nothing.
func failSpan(span trace.Span, err error) error {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

var (
	shelfMu sync.Mutex
	shelf   = map[string]int{}
)

// takeFromShelf holds one lock for all teas. That is fine while it is quick. The lock fault
// writes a ledger under it, and then every order waits for the one in front. The mutex profile
// blames the holder, the block profile shows the waiters, and both name this function.
//
//go:noinline
func takeFromShelf(tea string, quantity int) int {
	shelfMu.Lock()
	defer shelfMu.Unlock()
	if shelf[tea] < quantity {
		shelf[tea] = 500 + quantity // a delivery
	}
	shelf[tea] -= quantity
	if on("lock") {
		writeLedger(time.Duration(level("lock")) * time.Millisecond)
	}
	return shelf[tea]
}

// writeLedger plays a slow disk. It sleeps, so no CPU profile will ever show it.
//
//go:noinline
func writeLedger(d time.Duration) { time.Sleep(d) }

// waitForWarehouse is the wait fault: a question to a slow partner. The process is idle while it
// waits, so the CPU profile is empty and the block profile has the answer.
//
//go:noinline
func waitForWarehouse(d time.Duration) {
	answer := make(chan struct{})
	time.AfterFunc(d, func() { close(answer) })
	<-answer
}

var confirmations atomic.Int64

// confirmWithSupplier is the errors fault. One call in every few fails, by count and not by
// chance, so that two runs look alike.
//
//go:noinline
func confirmWithSupplier(every int64) error {
	if confirmations.Add(1)%every == 0 {
		return errors.New("supplier did not confirm")
	}
	return nil
}
