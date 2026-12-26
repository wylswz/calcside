package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

const ScopeName = "calcside"

// Provider owns the active OpenTelemetry SDK providers and restores
// global defaults / flushes buffered telemetry on Shutdown.
type Provider struct {
	shutdownFns []func(context.Context) error
	prevLogger  *slog.Logger
}

// Shutdown flushes all pending traces, metrics, and (if enabled) logs.
func (p *Provider) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if p.prevLogger != nil {
		slog.SetDefault(p.prevLogger)
	}
	var errs []error
	for _, fn := range p.shutdownFns {
		if err := fn(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Init configures OpenTelemetry tracing, metrics, and optional logs.
// When cfg.Endpoint is empty, it installs W3C TraceContext propagation
// with no-op SDK exporters and zero network overhead.
func Init(ctx context.Context, cfg Config) (*Provider, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	p := &Provider{}
	if cfg.Endpoint == "" {
		return p, nil
	}

	svcName := cfg.ServiceName
	if svcName == "" {
		svcName = "calcside"
	}
	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName(svcName)),
		resource.WithHost(),
		resource.WithTelemetrySDK(),
	)
	if err != nil {
		return nil, err
	}

	endpointHost, urlPath, insecure := parseOTLPEndpoint(cfg.Endpoint, cfg.Insecure)

	// 1. Trace Provider (OTLP/HTTP)
	traceOpts := []otlptracehttp.Option{otlptracehttp.WithEndpoint(endpointHost)}
	if urlPath != "" {
		traceOpts = append(traceOpts, otlptracehttp.WithURLPath(strings.TrimRight(urlPath, "/")+"/v1/traces"))
	}
	if insecure {
		traceOpts = append(traceOpts, otlptracehttp.WithInsecure())
	}
	if len(cfg.Headers) > 0 {
		traceOpts = append(traceOpts, otlptracehttp.WithHeaders(cfg.Headers))
	}
	traceExp, err := otlptracehttp.New(ctx, traceOpts...)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))),
		sdktrace.WithBatcher(traceExp),
	)
	otel.SetTracerProvider(tp)
	p.shutdownFns = append(p.shutdownFns, tp.Shutdown)

	// 2. Meter Provider (OTLP/HTTP periodic push)
	metricOpts := []otlpmetrichttp.Option{otlpmetrichttp.WithEndpoint(endpointHost)}
	if urlPath != "" {
		metricOpts = append(metricOpts, otlpmetrichttp.WithURLPath(strings.TrimRight(urlPath, "/")+"/v1/metrics"))
	}
	if insecure {
		metricOpts = append(metricOpts, otlpmetrichttp.WithInsecure())
	}
	if len(cfg.Headers) > 0 {
		metricOpts = append(metricOpts, otlpmetrichttp.WithHeaders(cfg.Headers))
	}
	metricExp, err := otlpmetrichttp.New(ctx, metricOpts...)
	if err != nil {
		_ = p.Shutdown(ctx)
		return nil, err
	}
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExp, sdkmetric.WithInterval(cfg.MetricInterval))),
	)
	otel.SetMeterProvider(mp)
	p.shutdownFns = append(p.shutdownFns, mp.Shutdown)

	// 3. Optional Logger Provider (OTLP/HTTP bridged from slog)
	if cfg.LogsEnabled {
		logOpts := []otlploghttp.Option{otlploghttp.WithEndpoint(endpointHost)}
		if urlPath != "" {
			logOpts = append(logOpts, otlploghttp.WithURLPath(strings.TrimRight(urlPath, "/")+"/v1/logs"))
		}
		if insecure {
			logOpts = append(logOpts, otlploghttp.WithInsecure())
		}
		if len(cfg.Headers) > 0 {
			logOpts = append(logOpts, otlploghttp.WithHeaders(cfg.Headers))
		}
		logExp, err := otlploghttp.New(ctx, logOpts...)
		if err != nil {
			_ = p.Shutdown(ctx)
			return nil, err
		}
		lp := sdklog.NewLoggerProvider(
			sdklog.WithResource(res),
			sdklog.WithProcessor(sdklog.NewBatchProcessor(logExp)),
		)
		otellog.SetLoggerProvider(lp)
		p.shutdownFns = append(p.shutdownFns, lp.Shutdown)

		prev := slog.Default()
		p.prevLogger = prev
		bridge := otelslog.NewHandler(ScopeName, otelslog.WithLoggerProvider(lp))
		// Use a direct stderr TextHandler for local output rather than
		// prev.Handler(): Go's defaultHandler writes through stdlib log,
		// which slog.SetDefault redirects back into the new default handler
		// and would deadlock on log's mutex.
		local := slog.NewTextHandler(os.Stderr, nil)
		slog.SetDefault(slog.New(teeHandler{local: local, otel: bridge}))
	}

	slog.Info("opentelemetry enabled",
		"service", svcName,
		"endpoint", endpointHost,
		"logs_enabled", cfg.LogsEnabled,
		"sample_ratio", cfg.SampleRatio,
		"metric_interval", cfg.MetricInterval.String(),
	)
	return p, nil
}

func parseOTLPEndpoint(raw string, insecureFlag bool) (host, basePath string, insecure bool) {
	insecure = insecureFlag
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			if u.Scheme == "http" {
				insecure = true
			}
			bp := strings.TrimRight(u.Path, "/")
			return u.Host, bp, insecure
		}
	}
	return raw, "", insecure
}

// teeHandler fans out slog records to both the existing local handler
// and the OTel log bridge, preserving trace_id/span_id context.
type teeHandler struct {
	local slog.Handler
	otel  slog.Handler
}

func (t teeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return t.local.Enabled(ctx, level) || t.otel.Enabled(ctx, level)
}

func (t teeHandler) Handle(ctx context.Context, r slog.Record) error {
	var err1, err2 error
	if t.local.Enabled(ctx, r.Level) {
		err1 = t.local.Handle(ctx, r.Clone())
	}
	if t.otel.Enabled(ctx, r.Level) {
		err2 = t.otel.Handle(ctx, r.Clone())
	}
	return errors.Join(err1, err2)
}

func (t teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return teeHandler{
		local: t.local.WithAttrs(attrs),
		otel:  t.otel.WithAttrs(attrs),
	}
}

func (t teeHandler) WithGroup(name string) slog.Handler {
	return teeHandler{
		local: t.local.WithGroup(name),
		otel:  t.otel.WithGroup(name),
	}
}
