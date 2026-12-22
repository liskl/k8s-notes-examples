package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	goruntime "runtime"

	otelpyroscope "github.com/grafana/otel-profiling-go"
	"github.com/grafana/pyroscope-go"
	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// tracer makes the spans we write by hand. It does nothing until startTelemetry runs.
var tracer = otel.Tracer("teashop")

// startTelemetry turns on traces, metrics and, by their own switches, SDK logs and profiles.
// It returns the function that flushes them all. The exporters read the standard variables
// themselves: OTEL_EXPORTER_OTLP_ENDPOINT, OTEL_METRIC_EXPORT_INTERVAL and the rest.
func startTelemetry(ctx context.Context, role string) (func(context.Context) error, error) {
	if os.Getenv("TELEMETRY") == "off" {
		return func(context.Context) error { return nil }, nil
	}
	// An exporter that cannot export must say so where it still can: on stdout.
	stdout := slog.New(stdoutLogs())
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		stdout.Error("telemetry failed", "err", err.Error())
	}))

	// The resource says who is speaking. OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES win.
	who, err1 := resource.New(ctx, resource.WithTelemetrySDK(),
		resource.WithAttributes(attribute.String("service.name", role),
			attribute.String("service.version", version)),
		resource.WithFromEnv())
	spans, err2 := otlptracegrpc.New(ctx)
	points, err3 := otlpmetricgrpc.New(ctx)
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	traces := sdktrace.NewTracerProvider(sdktrace.WithResource(who), sdktrace.WithBatcher(spans))
	// Exemplars need no switch: a measurement made inside a sampled span keeps its trace ID.
	metrics := sdkmetric.NewMeterProvider(sdkmetric.WithResource(who),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(points)))
	flush := []func(context.Context) error{traces.Shutdown, metrics.Shutdown}

	if os.Getenv("SDK_LOGS") == "on" {
		records, err := otlploggrpc.New(ctx)
		if err != nil {
			return nil, err
		}
		logs := sdklog.NewLoggerProvider(sdklog.WithResource(who),
			sdklog.WithProcessor(sdklog.NewBatchProcessor(records)))
		flush = append(flush, logs.Shutdown)
		slog.SetDefault(slog.New(slog.NewMultiHandler(stdoutLogs(),
			otelslog.NewHandler("teashop", otelslog.WithLoggerProvider(logs)))))
	}

	var provider trace.TracerProvider = traces
	if addr := os.Getenv("PYROSCOPE_ADDRESS"); addr != "" {
		profiler, err := startProfiler(addr, who)
		if err != nil {
			return nil, err
		}
		flush = append(flush, func(context.Context) error { return profiler.Stop() })
		// This wrapper labels CPU samples with the span that was running: span profiles.
		provider = otelpyroscope.NewTracerProvider(traces)
	}
	otel.SetTracerProvider(provider) // once: tracer, above, follows the first call only
	otel.SetMeterProvider(metrics)
	// Without this line no traceparent header is ever written or read.
	otel.SetTextMapPropagator(propagation.TraceContext{})

	return func(ctx context.Context) error {
		var err error
		for _, f := range flush {
			err = errors.Join(err, f(ctx))
		}
		return err
	}, runtime.Start() // the Go runtime's own metrics: go.memory.used, go.goroutine.count, ...
}

// startProfiler pushes to Pyroscope: CPU every 30 seconds, the rest every 15. It takes its names from the
// OpenTelemetry resource, because Grafana finds a span's profile by comparing the two.
func startProfiler(addr string, who *resource.Resource) (*pyroscope.Profiler, error) {
	name := func(key attribute.Key) string {
		v, _ := who.Set().Value(key)
		return v.AsString()
	}
	goruntime.SetMutexProfileFraction(1)  // every contended lock; a busier service samples
	goruntime.SetBlockProfileRate(10_000) // one sample per 10 microseconds of waiting
	return pyroscope.Start(pyroscope.Config{
		ServerAddress:   addr,
		ApplicationName: name("service.name"),
		Tags: map[string]string{
			"service_namespace": name("service.namespace"), "version": name("service.version")},
		Logger: profilerLog{},
		ProfileTypes: []pyroscope.ProfileType{
			pyroscope.ProfileCPU,
			pyroscope.ProfileAllocObjects, pyroscope.ProfileAllocSpace,
			pyroscope.ProfileInuseObjects, pyroscope.ProfileInuseSpace,
			pyroscope.ProfileGoroutines, pyroscope.ProfileGoroutineLeak,
			pyroscope.ProfileMutexCount, pyroscope.ProfileMutexDuration,
			pyroscope.ProfileBlockCount, pyroscope.ProfileBlockDuration,
		},
	})
}

// profilerLog keeps the profiler's errors and drops its chatter.
type profilerLog struct{}

func (profilerLog) Infof(string, ...any)  {}
func (profilerLog) Debugf(string, ...any) {}
func (profilerLog) Errorf(format string, args ...any) {
	slog.Error("profile push failed", "err", fmt.Sprintf(format, args...))
}

// stdoutLogs writes one JSON object a line and adds the current span to each.
func stdoutLogs() slog.Handler { return traceIDs{slog.NewJSONHandler(os.Stdout, nil)} }

// traceIDs is the whole join between a log line and its trace. It works only for calls that
// pass a context: slog.InfoContext, not slog.Info.
type traceIDs struct{ slog.Handler }

func (h traceIDs) Handle(ctx context.Context, r slog.Record) error {
	if span := trace.SpanContextFromContext(ctx); span.IsValid() {
		r = r.Clone()
		r.AddAttrs(slog.String("trace_id", span.TraceID().String()),
			slog.String("span_id", span.SpanID().String()))
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs keeps the wrapper on when somebody calls slog.With.
func (h traceIDs) WithAttrs(a []slog.Attr) slog.Handler {
	return traceIDs{h.Handler.WithAttrs(a)}
}
