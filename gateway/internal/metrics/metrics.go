package metrics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Metrics struct {
	Registry       *prometheus.Registry
	Requests       *prometheus.CounterVec
	Latency        *prometheus.HistogramVec
	AuthFail       prometheus.Counter
	Limited        *prometheus.CounterVec
	CacheHits      prometheus.Counter
	CacheMisses    prometheus.Counter
	Fallbacks      prometheus.Counter
	ProviderErrors *prometheus.CounterVec
	Tokens         *prometheus.CounterVec
	CostMicros     prometheus.Counter
}

func New() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector())
	reg.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	m := &Metrics{Registry: reg}
	m.Requests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "llm_gateway_requests_total",
		Help: "Chat completion requests handled by the gateway.",
	}, []string{"code", "tenant"})
	m.Latency = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "llm_gateway_request_duration_seconds",
		Help:    "Gateway request latency, including provider time.",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
	}, []string{"cache"})
	m.AuthFail = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_auth_failures_total",
		Help: "Requests rejected for missing or invalid API keys.",
	})
	m.Limited = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "llm_gateway_limited_total",
		Help: "Requests rejected by token or budget limits.",
	}, []string{"reason"})
	m.CacheHits = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_cache_hits_total",
		Help: "Exact-match cache hits.",
	})
	m.CacheMisses = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_cache_misses_total",
		Help: "Exact-match cache misses.",
	})
	m.Fallbacks = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_fallbacks_total",
		Help: "Requests that succeeded on a fallback provider or model.",
	})
	m.ProviderErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "llm_gateway_provider_errors_total",
		Help: "Provider call failures.",
	}, []string{"provider"})
	m.Tokens = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "llm_gateway_tokens_total",
		Help: "Tokens billed after provider reconciliation.",
	}, []string{"direction"})
	m.CostMicros = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_cost_microdollars_total",
		Help: "Reconciled cost in microdollars.",
	})
	reg.MustRegister(
		m.Requests, m.Latency, m.AuthFail, m.Limited, m.CacheHits, m.CacheMisses,
		m.Fallbacks, m.ProviderErrors, m.Tokens, m.CostMicros,
	)
	return m
}

func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}

func (m *Metrics) Observe(tenant string, status int, cache string, d time.Duration) {
	if tenant == "" {
		tenant = "unknown"
	}
	m.Requests.WithLabelValues(strconv.Itoa(status), tenant).Inc()
	m.Latency.WithLabelValues(cache).Observe(d.Seconds())
}
