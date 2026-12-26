// Package telemetry configures OpenTelemetry distributed tracing, key
// metrics push, and optional trace-correlated OTLP log export for
// Calcside API and Worker processes.
package telemetry

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	common "calcside/internal/config"
)

// Config controls OpenTelemetry OTLP/HTTP export for traces, metrics,
// and optional logs. An empty Endpoint keeps OTel in zero-overhead
// no-op mode while still installing W3C TraceContext propagation.
type Config struct {
	Endpoint       string
	Insecure       bool
	ServiceName    string
	Headers        map[string]string
	rawHeaders     string
	SampleRatio    float64
	MetricInterval time.Duration
	LogsEnabled    bool
}

// RegisterFlags binds --otel-* flags onto fs with CALCSIDE_OTEL_* and
// standard OTEL_* environment variable defaults.
func RegisterFlags(fs *flag.FlagSet, c *Config, defaultService string) {
	defaultEndpoint := common.EnvOr("OTEL_ENDPOINT", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	defaultSvc := common.EnvOr("OTEL_SERVICE_NAME", os.Getenv("OTEL_SERVICE_NAME"))
	if defaultSvc == "" {
		defaultSvc = defaultService
	}
	defaultSample := 1.0
	if raw := common.EnvOr("OTEL_SAMPLE_RATIO", ""); raw != "" {
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			defaultSample = f
		}
	}
	fs.StringVar(&c.Endpoint, "otel-endpoint", defaultEndpoint, "OTLP/HTTP collector endpoint (e.g. http://localhost:4318); empty disables OTel export")
	fs.BoolVar(&c.Insecure, "otel-insecure", common.EnvBool("OTEL_INSECURE", false), "allow plaintext HTTP for OTLP export (inferred when endpoint uses http://)")
	fs.StringVar(&c.ServiceName, "otel-service-name", defaultSvc, "OpenTelemetry service.name resource attribute")
	fs.Float64Var(&c.SampleRatio, "otel-sample-ratio", defaultSample, "trace head-sampling ratio in [0.0, 1.0]")
	fs.DurationVar(&c.MetricInterval, "otel-metric-interval", common.EnvDur("OTEL_METRIC_INTERVAL", 15*time.Second), "OTLP metric push interval")
	fs.BoolVar(&c.LogsEnabled, "otel-logs-enabled", common.EnvBool("OTEL_LOGS_ENABLED", false), "enable optional OTLP structured log push bridged from slog")
	fs.StringVar(&c.rawHeaders, "otel-headers", common.EnvOr("OTEL_HEADERS", os.Getenv("OTEL_EXPORTER_OTLP_HEADERS")), "comma-separated k=v headers sent to the OTLP collector (e.g. Authorization=Bearer ...)")
}

// ParseHeaders parses comma-separated "k=v" pairs into a header map.
func ParseHeaders(raw string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if ok && k != "" {
			out[k] = v
		}
	}
	return out
}

// Normalize validates and normalizes Config fields.
func (c *Config) Normalize() error {
	c.Endpoint = strings.TrimSpace(c.Endpoint)
	if len(c.Headers) == 0 && c.rawHeaders != "" {
		c.Headers = ParseHeaders(c.rawHeaders)
	}
	if c.SampleRatio < 0 || c.SampleRatio > 1 {
		return fmt.Errorf("--otel-sample-ratio must be between 0.0 and 1.0")
	}
	if c.MetricInterval <= 0 {
		c.MetricInterval = 15 * time.Second
	}
	if c.Endpoint != "" {
		if strings.HasPrefix(c.Endpoint, "http://") || strings.HasPrefix(c.Endpoint, "https://") {
			u, err := url.Parse(c.Endpoint)
			if err != nil || u.Host == "" {
				return fmt.Errorf("--otel-endpoint: invalid URL %q", c.Endpoint)
			}
			if u.Scheme == "http" {
				c.Insecure = true
			}
		}
	}
	return nil
}
