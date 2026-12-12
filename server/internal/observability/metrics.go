package observability

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type httpKey struct {
	service     string
	method      string
	statusClass string
}

type gaugeProvider struct {
	name string
	help string
	fn   func() float64
}

// Metrics is a low-cardinality, dependency-free Prometheus text exposition
// registry. Series never carry tenant secrets, user IDs, or raw code.
type Metrics struct {
	mu              sync.RWMutex
	httpCounts      map[httpKey]*atomic.Int64
	httpDurMicros   map[string]*atomic.Int64
	httpDurCount    map[string]*atomic.Int64
	execCounts      map[string]*atomic.Int64
	execActive      atomic.Int64
	objectStoreErrs atomic.Int64
	gaugeProviders  []gaugeProvider
}

// DefaultMetrics is the process-global operational metrics registry.
var DefaultMetrics = NewMetrics()

func NewMetrics() *Metrics {
	return &Metrics{
		httpCounts:    make(map[httpKey]*atomic.Int64),
		httpDurMicros: make(map[string]*atomic.Int64),
		httpDurCount:  make(map[string]*atomic.Int64),
		execCounts:    make(map[string]*atomic.Int64),
	}
}

func statusClassOf(status int) string {
	switch {
	case status >= 500:
		return "5xx"
	case status >= 400:
		return "4xx"
	case status >= 300:
		return "3xx"
	case status >= 200:
		return "2xx"
	default:
		return "other"
	}
}

func (m *Metrics) ObserveHTTP(service, method string, status int, dur time.Duration) {
	if m == nil {
		return
	}
	k := httpKey{service: service, method: method, statusClass: statusClassOf(status)}
	m.mu.RLock()
	cnt := m.httpCounts[k]
	sum := m.httpDurMicros[service]
	dcnt := m.httpDurCount[service]
	m.mu.RUnlock()
	if cnt == nil || sum == nil || dcnt == nil {
		m.mu.Lock()
		if m.httpCounts[k] == nil {
			m.httpCounts[k] = &atomic.Int64{}
		}
		cnt = m.httpCounts[k]
		if m.httpDurMicros[service] == nil {
			m.httpDurMicros[service] = &atomic.Int64{}
		}
		sum = m.httpDurMicros[service]
		if m.httpDurCount[service] == nil {
			m.httpDurCount[service] = &atomic.Int64{}
		}
		dcnt = m.httpDurCount[service]
		m.mu.Unlock()
	}
	cnt.Add(1)
	sum.Add(dur.Microseconds())
	dcnt.Add(1)
}

func (m *Metrics) IncExecution(status string) {
	if m == nil {
		return
	}
	m.mu.RLock()
	cnt := m.execCounts[status]
	m.mu.RUnlock()
	if cnt == nil {
		m.mu.Lock()
		if m.execCounts[status] == nil {
			m.execCounts[status] = &atomic.Int64{}
		}
		cnt = m.execCounts[status]
		m.mu.Unlock()
	}
	cnt.Add(1)
}

func (m *Metrics) TrackActiveExecution() func() {
	if m == nil {
		return func() {}
	}
	m.execActive.Add(1)
	var once sync.Once
	return func() {
		once.Do(func() { m.execActive.Add(-1) })
	}
}

func (m *Metrics) IncObjectStoreError() {
	if m != nil {
		m.objectStoreErrs.Add(1)
	}
}

// RegisterGauge adds a scraped operational gauge (e.g., DB pool stats, audit
// queue depth/drops, live worker count). Replacing an existing name updates it.
func (m *Metrics) RegisterGauge(name, help string, fn func() float64) {
	if m == nil || name == "" || fn == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.gaugeProviders {
		if m.gaugeProviders[i].name == name {
			m.gaugeProviders[i] = gaugeProvider{name: name, help: help, fn: fn}
			return
		}
	}
	m.gaugeProviders = append(m.gaugeProviders, gaugeProvider{name: name, help: help, fn: fn})
}

// Handler renders Prometheus text exposition format (version 0.0.4).
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		var sb strings.Builder

		m.mu.RLock()
		httpKeys := make([]httpKey, 0, len(m.httpCounts))
		for k := range m.httpCounts {
			httpKeys = append(httpKeys, k)
		}
		sort.Slice(httpKeys, func(i, j int) bool {
			if httpKeys[i].service != httpKeys[j].service {
				return httpKeys[i].service < httpKeys[j].service
			}
			if httpKeys[i].method != httpKeys[j].method {
				return httpKeys[i].method < httpKeys[j].method
			}
			return httpKeys[i].statusClass < httpKeys[j].statusClass
		})
		sb.WriteString("# HELP calcside_http_requests_total Total HTTP requests handled.\n")
		sb.WriteString("# TYPE calcside_http_requests_total counter\n")
		for _, k := range httpKeys {
			fmt.Fprintf(&sb, "calcside_http_requests_total{service=%q,method=%q,status_class=%q} %d\n",
				k.service, k.method, k.statusClass, m.httpCounts[k].Load())
		}

		services := make([]string, 0, len(m.httpDurCount))
		for svc := range m.httpDurCount {
			services = append(services, svc)
		}
		sort.Strings(services)
		sb.WriteString("# HELP calcside_http_request_duration_seconds Cumulative HTTP request latency.\n")
		sb.WriteString("# TYPE calcside_http_request_duration_seconds summary\n")
		for _, svc := range services {
			fmt.Fprintf(&sb, "calcside_http_request_duration_seconds_sum{service=%q} %.6f\n",
				svc, float64(m.httpDurMicros[svc].Load())/1e6)
			fmt.Fprintf(&sb, "calcside_http_request_duration_seconds_count{service=%q} %d\n",
				svc, m.httpDurCount[svc].Load())
		}

		execStatuses := make([]string, 0, len(m.execCounts))
		for st := range m.execCounts {
			execStatuses = append(execStatuses, st)
		}
		sort.Strings(execStatuses)
		sb.WriteString("# HELP calcside_executions_total Total executions completed by status.\n")
		sb.WriteString("# TYPE calcside_executions_total counter\n")
		for _, st := range execStatuses {
			fmt.Fprintf(&sb, "calcside_executions_total{status=%q} %d\n", st, m.execCounts[st].Load())
		}

		sb.WriteString("# HELP calcside_executions_active Currently in-flight executions.\n")
		sb.WriteString("# TYPE calcside_executions_active gauge\n")
		fmt.Fprintf(&sb, "calcside_executions_active %d\n", m.execActive.Load())

		sb.WriteString("# HELP calcside_object_store_errors_total Runtime object store errors.\n")
		sb.WriteString("# TYPE calcside_object_store_errors_total counter\n")
		fmt.Fprintf(&sb, "calcside_object_store_errors_total %d\n", m.objectStoreErrs.Load())

		gauges := make([]gaugeProvider, len(m.gaugeProviders))
		copy(gauges, m.gaugeProviders)
		m.mu.RUnlock()

		sort.Slice(gauges, func(i, j int) bool { return gauges[i].name < gauges[j].name })
		for _, g := range gauges {
			fmt.Fprintf(&sb, "# HELP %s %s\n", g.name, g.help)
			fmt.Fprintf(&sb, "# TYPE %s gauge\n", g.name)
			fmt.Fprintf(&sb, "%s %g\n", g.name, g.fn())
		}

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sb.String()))
	})
}
