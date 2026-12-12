// Package observability provides shared structured redacting logging, W3C
// trace-context and request-ID correlation, and Prometheus-format operational
// metrics across API and worker services.
package observability

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

const (
	HeaderRequestID   = "X-Request-Id"
	HeaderTraceparent = "traceparent"
)

type ctxKey int

const (
	ctxRequestID ctxKey = iota + 1
	ctxTraceID
	ctxSpanID
)

var traceparentRe = regexp.MustCompile(`^([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})$`)

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewRequestID generates an opaque correlation identifier for client 5xx responses.
func NewRequestID() string {
	return "req_" + randHex(12)
}

// WithRequestID stores a correlation request ID in ctx.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxRequestID, id)
}

// RequestIDFromContext returns the request correlation ID, or "" if unset.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ctxRequestID).(string)
	return v
}

// WithTrace stores W3C trace and span IDs in ctx.
func WithTrace(ctx context.Context, traceID, spanID string) context.Context {
	ctx = context.WithValue(ctx, ctxTraceID, traceID)
	return context.WithValue(ctx, ctxSpanID, spanID)
}

// TraceIDFromContext returns the active 32-hex W3C trace ID, or "" if unset.
func TraceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ctxTraceID).(string)
	return v
}

// SpanIDFromContext returns the active 16-hex W3C span ID, or "" if unset.
func SpanIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ctxSpanID).(string)
	return v
}

// Traceparent returns the formatted W3C traceparent header value for ctx, or "".
func Traceparent(ctx context.Context) string {
	tid := TraceIDFromContext(ctx)
	sid := SpanIDFromContext(ctx)
	if tid == "" || sid == "" {
		return ""
	}
	return fmt.Sprintf("00-%s-%s-01", tid, sid)
}

// ExtractOrStartTrace parses an inbound W3C traceparent header (creating a new
// child span ID under the same trace ID) or starts a fresh trace if absent or
// malformed. Also extracts or generates X-Request-Id.
func ExtractOrStartTrace(r *http.Request) (ctx context.Context, reqID, traceID, spanID string) {
	ctx = r.Context()
	reqID = strings.TrimSpace(r.Header.Get(HeaderRequestID))
	if reqID == "" || len(reqID) > 128 {
		reqID = NewRequestID()
	}
	tp := strings.ToLower(strings.TrimSpace(r.Header.Get(HeaderTraceparent)))
	if m := traceparentRe.FindStringSubmatch(tp); m != nil &&
		m[2] != "00000000000000000000000000000000" &&
		m[3] != "0000000000000000" {
		traceID = m[2]
	} else {
		traceID = randHex(16)
	}
	spanID = randHex(8)
	ctx = WithRequestID(ctx, reqID)
	ctx = WithTrace(ctx, traceID, spanID)
	return ctx, reqID, traceID, spanID
}

// InjectTrace writes W3C traceparent (with a fresh child span) and X-Request-Id
// headers onto an outbound HTTP request.
func InjectTrace(ctx context.Context, req *http.Request) {
	if req == nil || ctx == nil {
		return
	}
	if reqID := RequestIDFromContext(ctx); reqID != "" {
		req.Header.Set(HeaderRequestID, reqID)
	}
	if tid := TraceIDFromContext(ctx); tid != "" {
		childSpan := randHex(8)
		req.Header.Set(HeaderTraceparent, fmt.Sprintf("00-%s-%s-01", tid, childSpan))
	}
}
