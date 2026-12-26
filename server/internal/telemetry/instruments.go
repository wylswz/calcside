package telemetry

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// Tracer returns the shared Calcside OpenTelemetry tracer.
func Tracer() trace.Tracer {
	return otel.Tracer(ScopeName)
}

// SectionMetric describes one section execution outcome for metrics
// and optional trace-correlated structured logs.
// Note: high-cardinality identifiers (InstanceID, WorkspaceID, Section,
// ExecID) are emitted on traces and logs only — never as metric labels.
type SectionMetric struct {
	WorkspaceID string
	InstanceID  string
	Section     string
	ExecID      string
	Via         string // exec_section | run_sections | upstream | scratch
	Status      string // ok | error | reused | skipped | not_run | restored
	ErrorType   string
	DurationMs  int64
	Steps       int64
	OutputBytes int64
}

// RecordSectionExec pushes low-cardinality section metrics and emits a
// safe, trace-correlated structured log record (shipped via OTLP only
// when --otel-logs-enabled is set).
func RecordSectionExec(ctx context.Context, m SectionMetric) {
	meter := otel.Meter(ScopeName)
	attrs := metric.WithAttributes(
		attribute.String("status", m.Status),
		attribute.String("via", m.Via),
	)
	if c, err := meter.Int64Counter("calcside.section.executions",
		metric.WithDescription("Total notebook section executions by outcome and path")); err == nil {
		c.Add(ctx, 1, attrs)
	}
	if m.Status == "ok" || m.Status == "error" {
		if h, err := meter.Float64Histogram("calcside.section.duration_ms",
			metric.WithUnit("ms"),
			metric.WithDescription("Section execution duration in milliseconds")); err == nil {
			h.Record(ctx, float64(m.DurationMs), attrs)
		}
		if h, err := meter.Int64Histogram("calcside.section.steps",
			metric.WithUnit("{step}"),
			metric.WithDescription("Starlark VM steps consumed by a section execution")); err == nil {
			h.Record(ctx, m.Steps, attrs)
		}
		if h, err := meter.Int64Histogram("calcside.section.output_bytes",
			metric.WithUnit("By"),
			metric.WithDescription("Captured output bytes produced by a section execution")); err == nil {
			h.Record(ctx, m.OutputBytes, attrs)
		}
	}

	logAttrs := []any{
		"workspace_id", m.WorkspaceID,
		"instance_id", m.InstanceID,
		"section", m.Section,
		"exec_id", m.ExecID,
		"via", m.Via,
		"status", m.Status,
		"duration_ms", m.DurationMs,
		"steps", m.Steps,
		"output_bytes", m.OutputBytes,
	}
	if m.ErrorType != "" {
		logAttrs = append(logAttrs, "error_type", m.ErrorType)
	}
	if m.Status == "error" || m.Status == "restored" {
		slog.WarnContext(ctx, "section execution finished", logAttrs...)
	} else {
		slog.InfoContext(ctx, "section execution finished", logAttrs...)
	}
}

// AppInvokeMetric describes one published application invocation.
type AppInvokeMetric struct {
	WorkspaceID string
	AppID       string
	Entry       string
	RunID       string
	Status      string // succeeded | failed | waiting | error
	DurationMs  int64
}

// RecordAppInvoke records application invocation metrics and a safe,
// trace-correlated log record.
func RecordAppInvoke(ctx context.Context, m AppInvokeMetric) {
	meter := otel.Meter(ScopeName)
	entry := m.Entry
	if entry == "" {
		entry = "main"
	}
	attrs := metric.WithAttributes(
		attribute.String("status", m.Status),
		attribute.String("entry", entry),
	)
	if c, err := meter.Int64Counter("calcside.application.invocations",
		metric.WithDescription("Total published application invocations")); err == nil {
		c.Add(ctx, 1, attrs)
	}
	if h, err := meter.Float64Histogram("calcside.application.duration_ms",
		metric.WithUnit("ms"),
		metric.WithDescription("Published application invocation duration in milliseconds")); err == nil {
		h.Record(ctx, float64(m.DurationMs), attrs)
	}
	slog.InfoContext(ctx, "application invocation finished",
		"workspace_id", m.WorkspaceID,
		"application_id", m.AppID,
		"entry", entry,
		"run_id", m.RunID,
		"status", m.Status,
		"duration_ms", m.DurationMs,
	)
}

// RecordHTTPRequest records low-cardinality HTTP API request metrics.
func RecordHTTPRequest(ctx context.Context, method, route string, status int, durationMs int64) {
	meter := otel.Meter(ScopeName)
	if route == "" {
		route = "unmatched"
	}
	statusClass := "2xx"
	switch {
	case status >= 500:
		statusClass = "5xx"
	case status >= 400:
		statusClass = "4xx"
	case status >= 300:
		statusClass = "3xx"
	}
	if c, err := meter.Int64Counter("calcside.http.requests",
		metric.WithDescription("Total HTTP API requests")); err == nil {
		c.Add(ctx, 1, metric.WithAttributes(
			attribute.String("method", method),
			attribute.String("route", route),
			attribute.String("status_class", statusClass),
		))
	}
	if h, err := meter.Float64Histogram("calcside.http.duration_ms",
		metric.WithUnit("ms"),
		metric.WithDescription("HTTP API request duration in milliseconds")); err == nil {
		h.Record(ctx, float64(durationMs), metric.WithAttributes(
			attribute.String("method", method),
			attribute.String("route", route),
		))
	}
}
