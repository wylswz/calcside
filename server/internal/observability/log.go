package observability

import (
	"context"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"
)

const redactedValue = "[REDACTED]"

var sensitiveKeys = []string{
	"cookie",
	"set-cookie",
	"authorization",
	"password",
	"passwd",
	"secret",
	"token",
	"api_key",
	"apikey",
	"dsn",
	"credential",
	"private_key",
}

var sensitiveValuePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`),
	regexp.MustCompile(`(?i)\bBasic\s+[A-Za-z0-9+/=]+`),
	regexp.MustCompile(`\bcs_[A-Za-z0-9]{16,}\b`),
	regexp.MustCompile(`(?i)\bcs_session=[^;\s]+`),
	regexp.MustCompile(`(?i)(postgres(?:ql)?://[^:\s]+:)[^@\s]+@`),
}

func isSensitiveKey(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	for _, sk := range sensitiveKeys {
		if strings.Contains(lk, sk) {
			return true
		}
	}
	return false
}

// ScrubString removes bearer tokens, API keys, session cookies, and database
// passwords from free-form log strings.
func ScrubString(s string) string {
	if s == "" {
		return s
	}
	out := s
	for i, re := range sensitiveValuePatterns {
		if i == 4 {
			out = re.ReplaceAllString(out, "${1}[REDACTED]@")
		} else {
			out = re.ReplaceAllString(out, redactedValue)
		}
	}
	return out
}

func sanitizeAttr(a slog.Attr) slog.Attr {
	if isSensitiveKey(a.Key) {
		return slog.String(a.Key, redactedValue)
	}
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, ScrubString(a.Value.String()))
	case slog.KindGroup:
		gs := a.Value.Group()
		out := make([]slog.Attr, len(gs))
		for i, g := range gs {
			out[i] = sanitizeAttr(g)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	case slog.KindAny:
		if err, ok := a.Value.Any().(error); ok && err != nil {
			return slog.String(a.Key, ScrubString(err.Error()))
		}
	}
	return a
}

type redactingHandler struct {
	inner slog.Handler
}

// NewRedactingJSONHandler creates a structured JSON slog.Handler tagged with
// service that scrubs sensitive keys and credential patterns from all records.
func NewRedactingJSONHandler(w io.Writer, service string, opts *slog.HandlerOptions) slog.Handler {
	if w == nil {
		w = os.Stderr
	}
	base := slog.NewJSONHandler(w, opts)
	h := &redactingHandler{inner: base}
	if service != "" {
		return h.WithAttrs([]slog.Attr{slog.String("service", service)})
	}
	return h
}

func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *redactingHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, ScrubString(r.Message), r.PC)
	if tid := TraceIDFromContext(ctx); tid != "" {
		clean.AddAttrs(slog.String("trace_id", tid))
	}
	if rid := RequestIDFromContext(ctx); rid != "" {
		clean.AddAttrs(slog.String("request_id", rid))
	}
	r.Attrs(func(a slog.Attr) bool {
		clean.AddAttrs(sanitizeAttr(a))
		return true
	})
	return h.inner.Handle(ctx, clean)
}

func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		clean[i] = sanitizeAttr(a)
	}
	return &redactingHandler{inner: h.inner.WithAttrs(clean)}
}

func (h *redactingHandler) WithGroup(name string) slog.Handler {
	return &redactingHandler{inner: h.inner.WithGroup(name)}
}

// ConfigureDefaultLogger sets slog's global default logger to a redacting
// structured JSON logger for service.
func ConfigureDefaultLogger(service string) {
	slog.SetDefault(slog.New(NewRedactingJSONHandler(os.Stderr, service, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})))
}
