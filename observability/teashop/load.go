package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// tally is what the customers saw. It needs no telemetry, so it is also the check on telemetry.
type tally struct {
	mu     sync.Mutex
	took   []time.Duration
	failed int
}

func (t *tally) add(took time.Duration, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.took = append(t.took, took)
	if !ok {
		t.failed++
	}
}

func (t *tally) report() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.took) == 0 {
		return
	}
	slices.Sort(t.took)
	at := func(percent int) int64 { return t.took[(len(t.took)-1)*percent/100].Milliseconds() }
	slog.Info("customers served", "orders", len(t.took), "failed", t.failed,
		"p50_ms", at(50), "p95_ms", at(95), "max_ms", at(100))
	t.took, t.failed = nil, 0
}

// runLoad sends orders at random moments, on average rate a second, and never waits for an
// answer before the next one. Customers who queue politely would hide a slow shop.
func runLoad(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("load", flag.ExitOnError)
	target := flags.String("target", "http://front:8080", "the shop's address")
	host := flags.String("host", "", "Host header to send, when the target is the lab's Gateway")
	rate := flags.Float64("rate", 5, "orders a second")
	gold := flags.Float64("gold", 0.1, "share of the customers who are gold tier")
	customers := flags.Int("customers", 500, "how many different customers")
	count := flags.Int("count", 0, "stop after this many orders; 0 never stops")
	_ = flags.Parse(args)
	if *rate <= 0 || *customers < 1 {
		return fmt.Errorf("load needs a -rate above 0 and at least one of -customers")
	}
	slog.Info("open", "role", "load", "target", *target, "rate", *rate, "gold", *gold)

	var seen tally
	var waiting sync.WaitGroup
	defer func() { waiting.Wait(); seen.report() }()
	// A new connection for each order. A Service shares out connections, not requests, so with one
	// kept-alive connection a second front Pod would never see a customer.
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	slots := make(chan struct{}, 200) // no more than this many customers in the shop at once
	reports := time.NewTicker(10 * time.Second)
	defer reports.Stop()

	for sent := 0; *count == 0 || sent < *count; {
		gap := time.Duration(rand.ExpFloat64() / *rate * float64(time.Second))
		select {
		case <-ctx.Done():
			return nil
		case <-reports.C:
			seen.report()
		case <-time.After(gap):
			sent++
			slots <- struct{}{}
			waiting.Go(func() {
				defer func() { <-slots }()
				start := time.Now()
				ok := sendOrder(client, *target, *host, rand.IntN(*customers), *customers, *gold)
				seen.add(time.Since(start), ok)
			})
		}
	}
	return nil
}

// sendOrder orders as one customer. The first ones are gold: with 500 customers and a share of
// 0.1, c-0000 to c-0049. A customer keeps the same tier for good.
func sendOrder(client *http.Client, target, host string, id, customers int, gold float64) bool {
	teas := []string{"sencha", "assam", "oolong", "matcha"}
	form := url.Values{
		"customer": {fmt.Sprintf("c-%04d", id)},
		"password": {fmt.Sprintf("made-up-%04d", id)},
		"tier":     {"standard"},
		"tea":      {teas[rand.IntN(len(teas))]},
		"quantity": {fmt.Sprint(1 + rand.IntN(3))},
	}
	if float64(id) < gold*float64(customers) {
		form.Set("tier", "gold")
	}
	req, err := http.NewRequest("POST", target+"/order", strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = host // empty means the target's own name
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}
