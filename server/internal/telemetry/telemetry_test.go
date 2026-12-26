package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestOTLPExportTracesMetricsAndOptionalLogs(t *testing.T) {
	runCase := func(t *testing.T, logsEnabled bool) (traces, metrics, logs int64) {
		t.Helper()
		var tCount, mCount, lCount atomic.Int64
		var sawAuth atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Test-Token") == "secret-ok" {
				sawAuth.Store(true)
			}
			switch r.URL.Path {
			case "/v1/traces":
				tCount.Add(1)
			case "/v1/metrics":
				mCount.Add(1)
			case "/v1/logs":
				lCount.Add(1)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		ctx := context.Background()
		prov, err := Init(ctx, Config{
			Endpoint:       srv.URL,
			ServiceName:    "calcside-test",
			Headers:        map[string]string{"X-Test-Token": "secret-ok"},
			SampleRatio:    1.0,
			MetricInterval: 50 * time.Millisecond,
			LogsEnabled:    logsEnabled,
		})
		if err != nil {
			t.Fatalf("Init: %v", err)
		}

		sctx, span := Tracer().Start(ctx, "calcside.section.exec")
		RecordSectionExec(sctx, SectionMetric{
			WorkspaceID: "ws_1",
			InstanceID:  "ins_1",
			Section:     "fetch",
			ExecID:      "exe_1",
			Via:         "run_sections",
			Status:      "ok",
			DurationMs:  42,
			Steps:       1234,
			OutputBytes: 256,
		})
		span.End()

		shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := prov.Shutdown(shutCtx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if !sawAuth.Load() {
			t.Fatalf("expected custom OTLP header X-Test-Token to be sent")
		}
		return tCount.Load(), mCount.Load(), lCount.Load()
	}

	t.Run("logs_disabled_by_default", func(t *testing.T) {
		tr, me, lo := runCase(t, false)
		if tr == 0 {
			t.Fatalf("expected /v1/traces to receive payloads, got 0")
		}
		if me == 0 {
			t.Fatalf("expected /v1/metrics to receive payloads, got 0")
		}
		if lo != 0 {
			t.Fatalf("expected /v1/logs to receive 0 requests when LogsEnabled=false, got %d", lo)
		}
	})

	t.Run("logs_enabled_opt_in", func(t *testing.T) {
		tr, me, lo := runCase(t, true)
		if tr == 0 || me == 0 || lo == 0 {
			t.Fatalf("expected traces(%d), metrics(%d), and logs(%d) all > 0 when LogsEnabled=true", tr, me, lo)
		}
	})
}

func TestSectionMetricsLowCardinality(t *testing.T) {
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

	RecordSectionExec(ctx, SectionMetric{
		WorkspaceID: "ws_high_card",
		InstanceID:  "ins_high_card",
		Section:     "secret_section_name",
		ExecID:      "exe_123",
		Via:         "exec_section",
		Status:      "ok",
		DurationMs:  15,
		Steps:       500,
		OutputBytes: 64,
	})
	RecordAppInvoke(ctx, AppInvokeMetric{
		WorkspaceID: "ws_high_card",
		AppID:       "app_1",
		Entry:       "on_feishu",
		RunID:       "run_1",
		Status:      "succeeded",
		DurationMs:  88,
	})

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	found := map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			found[m.Name] = true
			// Verify no high-cardinality attributes leaked into metrics.
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, dp := range sum.DataPoints {
					if dp.Attributes.HasValue("instance_id") || dp.Attributes.HasValue("section") || dp.Attributes.HasValue("workspace_id") {
						t.Fatalf("high-cardinality label leaked onto metric %s", m.Name)
					}
				}
			}
		}
	}
	for _, want := range []string{
		"calcside.section.executions",
		"calcside.section.duration_ms",
		"calcside.section.steps",
		"calcside.section.output_bytes",
		"calcside.application.invocations",
		"calcside.application.duration_ms",
	} {
		if !found[want] {
			t.Fatalf("expected metric %q to be recorded, found %v", want, found)
		}
	}
}
