package sandbox

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRunSectionsEmitsOTelSpansAndMetrics(t *testing.T) {
	ctx := context.Background()

	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	defer func() { _ = tp.Shutdown(ctx) }()
	prevTP := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	defer otel.SetTracerProvider(prevTP)

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer func() { _ = mp.Shutdown(ctx) }()
	prevMP := otel.GetMeterProvider()
	otel.SetMeterProvider(mp)
	defer otel.SetMeterProvider(prevMP)

	env := newNBEnv(t)
	id := env.create(t)
	if _, err := env.svc.AddSection(ctx, env.actor, id, "fetch", "fetch data", "x = 21", "safe", ""); err != nil {
		t.Fatalf("AddSection fetch: %v", err)
	}
	if _, err := env.svc.AddSection(ctx, env.actor, id, "compute", "double x", "y = x * 2\nprint(y)", "safe", "fetch"); err != nil {
		t.Fatalf("AddSection compute: %v", err)
	}

	rep, err := env.svc.RunSections(ctx, env.actor, id, SectionSelector{All: true}, nil, false)
	if err != nil {
		t.Fatalf("RunSections: %v", err)
	}
	if len(rep.Results) != 2 || rep.Results[0].Status != "ok" || rep.Results[1].Status != "ok" {
		t.Fatalf("unexpected run report: %+v", rep.Results)
	}

	ended := sr.Ended()
	var sawParent bool
	secSpans := map[string]bool{}
	var parentTraceID string
	for _, sp := range ended {
		switch sp.Name() {
		case "calcside.notebook.run_sections":
			sawParent = true
			parentTraceID = sp.SpanContext().TraceID().String()
		case "calcside.section.exec":
			for _, kv := range sp.Attributes() {
				if string(kv.Key) == "calcside.section.name" {
					secSpans[kv.Value.AsString()] = true
				}
			}
			if parentTraceID != "" && sp.SpanContext().TraceID().String() != parentTraceID {
				t.Fatalf("section span trace ID %s != parent trace ID %s", sp.SpanContext().TraceID(), parentTraceID)
			}
		}
	}
	if !sawParent {
		t.Fatalf("expected calcside.notebook.run_sections parent span")
	}
	if !secSpans["fetch"] || !secSpans["compute"] {
		t.Fatalf("expected child calcside.section.exec spans for fetch and compute, got %v", secSpans)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatalf("Collect metrics: %v", err)
	}
	var execTotal int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == "calcside.section.executions" {
				if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
					for _, dp := range sum.DataPoints {
						execTotal += dp.Value
					}
				}
			}
		}
	}
	if execTotal < 2 {
		t.Fatalf("expected at least 2 calcside.section.executions metric increments, got %d", execTotal)
	}
}
