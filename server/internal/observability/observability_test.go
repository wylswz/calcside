package observability

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRedactingJSONHandlerScrubsSecretsAndHeaders(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewRedactingJSONHandler(&buf, "calcside-api", nil))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Set(HeaderTraceparent, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	ctx, reqID, traceID, _ := ExtractOrStartTrace(req)

	logger.ErrorContext(ctx, "auth failed with Bearer supersecrettoken and cs_1234567890abcdef1234567890",
		"cookie", "cs_session=secret-cookie-val",
		"authorization", "Bearer another-secret",
		"dsn", "postgres://admin:superpass@db:5432/calcside",
		"note", "seen cs_session=inline-secret in postgres://u:p@host:5432/db",
	)

	raw := buf.String()
	for _, forbidden := range []string{"supersecrettoken", "cs_1234567890abcdef1234567890", "secret-cookie-val", "another-secret", "superpass", "inline-secret", ":p@host"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("log output leaked %q:\n%s", forbidden, raw)
		}
	}
	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, raw)
	}
	if entry["service"] != "calcside-api" || entry["level"] != "ERROR" || entry["trace_id"] != traceID || entry["request_id"] != reqID {
		t.Fatalf("missing structured fields: %+v", entry)
	}
}

func TestTraceContextPropagation(t *testing.T) {
	in := httptest.NewRequest(http.MethodPost, "/api/v1/applications/app_1/invoke", nil)
	in.Header.Set(HeaderTraceparent, "00-0123456789abcdef0123456789abcdef-1111222233334444-01")
	ctx, reqID, tid, sid := ExtractOrStartTrace(in)
	if tid != "0123456789abcdef0123456789abcdef" || sid == "1111222233334444" {
		t.Fatalf("unexpected trace/span: tid=%s sid=%s", tid, sid)
	}

	out := httptest.NewRequest(http.MethodPost, "http://worker:8090/runtime/v1/invoke", nil)
	InjectTrace(ctx, out)
	tp := out.Header.Get(HeaderTraceparent)
	if !strings.HasPrefix(tp, "00-"+tid+"-") {
		t.Fatalf("outbound traceparent %q did not preserve trace id %s", tp, tid)
	}
	if out.Header.Get(HeaderRequestID) != reqID {
		t.Fatalf("outbound request id %q != %q", out.Header.Get(HeaderRequestID), reqID)
	}
}

func TestPrometheusMetricsExposition(t *testing.T) {
	m := NewMetrics()
	m.ObserveHTTP("api", "POST", 200, 15*time.Millisecond)
	m.IncExecution("ok")
	done := m.TrackActiveExecution()
	m.IncObjectStoreError()
	m.RegisterGauge("calcside_audit_queue_depth", "Pending audit events.", func() float64 { return 7 })
	m.RegisterGauge("calcside_audit_dropped_total", "Dropped audit events.", func() float64 { return 2 })

	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	done()
	body := w.Body.String()
	for _, want := range []string{
		`calcside_http_requests_total{service="api",method="POST",status_class="2xx"} 1`,
		`calcside_executions_total{status="ok"} 1`,
		`calcside_executions_active 1`,
		`calcside_object_store_errors_total 1`,
		`calcside_audit_queue_depth 7`,
		`calcside_audit_dropped_total 2`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics output missing %q:\n%s", want, body)
		}
	}
}
