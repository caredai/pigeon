// Package telemetry is the only place that initializes the OpenTelemetry
// SDK (architecture §2, §4.6). Libraries and the other packages of
// apps/server use the OTel API with the providers it returns.
//
// The standard OTEL_* environment variables configure it. A signal is
// exported only when they ask for it: OTEL_TRACES_EXPORTER,
// OTEL_METRICS_EXPORTER or OTEL_LOGS_EXPORTER names an exporter other than
// "none", or an OTLP endpoint (OTEL_EXPORTER_OTLP_ENDPOINT, or the
// signal's own OTEL_EXPORTER_OTLP_TRACES_ENDPOINT / _METRICS_ENDPOINT /
// _LOGS_ENDPOINT) is set. Otherwise, and with OTEL_SDK_DISABLED=true, the
// signal uses a no-op provider. Logs always go to stderr as JSON lines as
// well (Logger).
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	otellog "go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// ServiceName is the default service.name; OTEL_SERVICE_NAME overrides it.
const ServiceName = "pigeon"

// DeniedMetricKeys are attribute keys no control-plane metric may carry
// (architecture §2): tenant identifiers belong on spans and logs, and in
// the tenant telemetry pipeline (§4.6). A view drops them from every
// instrument, whatever the instrumentation records.
var DeniedMetricKeys = []attribute.Key{
	"project_id", "branch_id", "endpoint_id", "compute_id", "operation_id",
	"tenant_id", "timeline_id", "role_name", "database_name",
	"pigeon.project_id", "pigeon.branch_id", "pigeon.endpoint_id",
}

// Config selects the exporters.
type Config struct {
	// Version and Role become the service.version and pigeon.role
	// resource attributes.
	Version string
	Role    string
	// SpanExporter, MetricReader and LogExporter, when set, replace what
	// the OTEL_* variables choose for that signal. Tests use in-memory
	// ones. SpanExporter and LogExporter are called synchronously.
	SpanExporter sdktrace.SpanExporter
	MetricReader sdkmetric.Reader
	LogExporter  sdklog.Exporter
	// Log receives errors the SDK reports in the background; it defaults
	// to slog.Default().
	Log *slog.Logger
	// MetricsRoute turns metrics on and makes MetricsHandler serve them in
	// the Prometheus text format, besides any exporter the OTEL_*
	// variables select.
	MetricsRoute bool
}

// Telemetry holds the providers. Their zero-cost no-op variants stand in
// for disabled signals.
type Telemetry struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
	LoggerProvider otellog.LoggerProvider
	Propagator     propagation.TextMapPropagator
	// Traces, Metrics and Logs report whether the signal is exported.
	Traces, Metrics, Logs bool
	// MetricsHandler serves the metrics for a Prometheus scrape when
	// Config.MetricsRoute is set; nil otherwise.
	MetricsHandler http.Handler

	log      *slog.Logger
	shutdown []func(context.Context) error
}

// Noop returns a Telemetry that records nothing.
func Noop() *Telemetry {
	return &Telemetry{
		TracerProvider: tracenoop.NewTracerProvider(),
		MeterProvider:  metricnoop.NewMeterProvider(),
		LoggerProvider: lognoop.NewLoggerProvider(),
		Propagator:     propagator(),
		log:            slog.Default(),
	}
}

func propagator() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})
}

// New builds the providers. Call Shutdown when done, also after an error
// from a later startup step.
func New(ctx context.Context, cfg Config) (_ *Telemetry, err error) {
	t := Noop()
	if cfg.Log != nil {
		t.log = cfg.Log
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, t.Shutdown(context.WithoutCancel(ctx)))
		}
	}()
	disabled := strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true")
	traces := cfg.SpanExporter != nil || !disabled && wanted("OTEL_TRACES_EXPORTER", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
	exported := cfg.MetricReader != nil || !disabled && wanted("OTEL_METRICS_EXPORTER", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT")
	metrics := exported || cfg.MetricsRoute
	logs := cfg.LogExporter != nil || !disabled && wanted("OTEL_LOGS_EXPORTER", "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT")
	if !traces && !metrics && !logs {
		return t, nil
	}
	res, err := newResource(ctx, cfg)
	if err != nil {
		return t, err
	}
	if logs {
		// First, so that Shutdown stops it last and flushes what the
		// other shutdowns log.
		var proc sdklog.Processor
		if cfg.LogExporter != nil {
			proc = sdklog.NewSimpleProcessor(cfg.LogExporter)
		} else {
			exp, err := autoexport.NewLogExporter(ctx)
			if err != nil {
				return t, err
			}
			proc = sdklog.NewBatchProcessor(exp)
		}
		lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(proc), sdklog.WithResource(res))
		t.LoggerProvider, t.Logs = lp, true
		t.shutdown = append(t.shutdown, lp.Shutdown)
	}
	if traces {
		opt := sdktrace.WithSyncer(cfg.SpanExporter)
		if cfg.SpanExporter == nil {
			exp, err := autoexport.NewSpanExporter(ctx)
			if err != nil {
				return t, err
			}
			opt = sdktrace.WithBatcher(exp)
		}
		// The sampler follows OTEL_TRACES_SAMPLER (default parentbased_always_on).
		tp := sdktrace.NewTracerProvider(opt, sdktrace.WithResource(res))
		t.TracerProvider, t.Traces = tp, true
		t.shutdown = append(t.shutdown, tp.Shutdown)
	}
	if metrics {
		var opts []sdkmetric.Option
		if exported {
			reader := cfg.MetricReader
			if reader == nil {
				if reader, err = autoexport.NewMetricReader(ctx); err != nil {
					return t, err
				}
			}
			opts = append(opts, sdkmetric.WithReader(reader))
		}
		if cfg.MetricsRoute {
			// A registry of its own: only what the meter provider
			// records, under the same view.
			reg := prometheus.NewRegistry()
			exp, err := otelprom.New(otelprom.WithRegisterer(reg))
			if err != nil {
				return t, err
			}
			opts = append(opts, sdkmetric.WithReader(exp))
			t.MetricsHandler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
		}
		mp := sdkmetric.NewMeterProvider(append(opts,
			sdkmetric.WithResource(res),
			sdkmetric.WithView(sdkmetric.NewView(
				sdkmetric.Instrument{Name: "*"},
				sdkmetric.Stream{AttributeFilter: attribute.NewDenyKeysFilter(DeniedMetricKeys...)},
			)))...,
		)
		t.MeterProvider, t.Metrics = mp, true
		t.shutdown = append(t.shutdown, mp.Shutdown)
	}
	return t, nil
}

// wanted reports whether the OTEL_* variables ask to export a signal.
func wanted(exporterVar, endpointVar string) bool {
	if e := strings.TrimSpace(os.Getenv(exporterVar)); e != "" {
		return e != "none"
	}
	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv(endpointVar) != ""
}

func newResource(ctx context.Context, cfg Config) (*resource.Resource, error) {
	attrs := []attribute.KeyValue{attribute.String("service.name", ServiceName)}
	if cfg.Version != "" {
		attrs = append(attrs, attribute.String("service.version", cfg.Version))
	}
	if cfg.Role != "" {
		attrs = append(attrs, attribute.String("pigeon.role", cfg.Role))
	}
	// Later detectors win: OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES
	// override the defaults.
	res, err := resource.New(ctx,
		resource.WithAttributes(attrs...),
		resource.WithTelemetrySDK(),
		resource.WithFromEnv(),
	)
	if errors.Is(err, resource.ErrPartialResource) {
		err = nil
	}
	return res, err
}

// Install makes the providers and the propagator the global ones, for
// libraries that use the globals (the Docker client's otelhttp), and logs
// the SDK's background errors.
func (t *Telemetry) Install() {
	otel.SetTracerProvider(t.TracerProvider)
	otel.SetMeterProvider(t.MeterProvider)
	otel.SetTextMapPropagator(t.Propagator)
	log := t.log
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { log.Warn("opentelemetry", "err", err) }))
}

// Shutdown flushes and stops the exporters.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	var errs []error
	for i := len(t.shutdown) - 1; i >= 0; i-- {
		errs = append(errs, t.shutdown[i](ctx))
	}
	t.shutdown = nil
	return errors.Join(errs...)
}

// ChildSpansOnly wraps tp so that its tracers start spans only inside an
// existing trace. Database spans then belong to the request or job that
// issued the query, and River's polling and the background loops, which
// run outside any trace, create none.
func ChildSpansOnly(tp trace.TracerProvider) trace.TracerProvider {
	return childOnlyProvider{tp: tp}
}

type childOnlyProvider struct {
	embedded.TracerProvider
	tp trace.TracerProvider
}

func (p childOnlyProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return childOnlyTracer{tracer: p.tp.Tracer(name, opts...)}
}

type childOnlyTracer struct {
	embedded.Tracer
	tracer trace.Tracer
}

func (t childOnlyTracer) Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		// The non-recording span of ctx: ending it does nothing.
		return ctx, trace.SpanFromContext(ctx)
	}
	return t.tracer.Start(ctx, name, opts...)
}
