// Command teashop is the demo application of Field Guide 12: a tea shop in one binary.
//
//	customer --> front ---> pricing    HTTP:  what does it cost?
//	               |------> stock      HTTP:  take it off the shelf
//	               '------> worker     queue: pack it, later
//
// The first word on the command line picks the role. front, pricing, stock and worker are the
// shop. load plays the customers, pager receives Alertmanager's webhook, and fault turns the
// built-in bugs of faults.go on and off in the role it runs next to.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	_ "net/http/pprof" // Go's own profiles, served on the admin port only
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

var version = "dev" // set at build time: -ldflags "-X main.version=1.0.0"

const usage = `usage: teashop <role>
  front | pricing | stock | worker    run one part of the shop
  load  [-rate 5] [-gold 0.1] [-host teashop.localhost]
                                      send orders to front
  pager [-deadman 3m]                 print the alerts Alertmanager sends
  fault [name | name=number | name=off]...
                                      switch faults in this role; no name lists them`

func main() {
	slog.SetDefault(slog.New(stdoutLogs()))
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var err error
	switch role, args := os.Args[1], os.Args[2:]; role {
	case "front", "pricing", "stock", "worker":
		err = runShop(ctx, role)
	case "load":
		err = runLoad(ctx, args)
	case "pager":
		err = runPager(ctx, args)
	case "fault":
		err = runFault(args)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		slog.Error("stopped", "err", err)
		os.Exit(1)
	}
}

// runShop runs one of the four traced roles until SIGTERM, then leaves in order: no new
// requests, finish the work in hand, flush the telemetry. Skip the last step and the final
// ten seconds of spans and metrics never leave the process.
func runShop(ctx context.Context, role string) error {
	flush, err := startTelemetry(ctx, role)
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	if err := startFaults(role); err != nil {
		return err
	}

	mux := http.NewServeMux()
	finish := func() {}
	switch role {
	case "front":
		handle(mux, "POST /order", takeOrder)
	case "pricing":
		handle(mux, "GET /quote", quote)
	case "stock":
		handle(mux, "POST /reserve", reserve)
	case "worker":
		finish = mountWorker(mux)
	}
	err = serve(ctx, role, mux)
	finish()

	last, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return errors.Join(err, flush(last))
}

// handle mounts one route behind otelhttp, which gives it a server span and the metric
// http.server.request.duration. Both are named after the route, never after the raw path:
// a name must come from a short list.
func handle(mux *http.ServeMux, route string, h http.HandlerFunc) {
	mux.Handle(route, otelhttp.NewHandler(h, route))
}

// serve answers on two ports until ctx ends: the public one, and an admin one that listens on
// localhost unless ADMIN_ADDR says otherwise. /healthz is outside handle, so probes leave no
// spans.
func serve(ctx context.Context, role string, public *http.ServeMux) error {
	public.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})

	admin := http.NewServeMux()
	admin.HandleFunc("GET /faults", func(w http.ResponseWriter, _ *http.Request) {
		listFaults(w, role)
	})
	admin.HandleFunc("POST /faults", func(w http.ResponseWriter, r *http.Request) {
		changeFaults(w, r, role)
	})
	admin.Handle("GET /debug/pprof/", http.DefaultServeMux)

	servers := []*http.Server{
		{Addr: env("LISTEN_ADDR", ":8080"), Handler: public},
		{Addr: env("ADMIN_ADDR", "localhost:8081"), Handler: admin},
	}
	failed := make(chan error, len(servers))
	for _, s := range servers {
		s.ReadHeaderTimeout = 5 * time.Second
		go func() { failed <- s.ListenAndServe() }()
	}
	slog.Info("open", "role", role, "version", version, "addr", servers[0].Addr)

	var err error
	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	last, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		err = errors.Join(err, s.Shutdown(last))
	}
	slog.Info("closed", "role", role)
	return err
}

func env(name, otherwise string) string { return cmp.Or(os.Getenv(name), otherwise) }
