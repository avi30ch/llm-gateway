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
	Allowed        prometheus.Counter
	Limited        prometheus.Counter
	Latency        prometheus.Histogram
	AuthFail       prometheus.Counter
	CacheHits      prometheus.Counter
	CacheMisses    prometheus.Counter
	Fallbacks      prometheus.Counter
	ProviderErrors *prometheus.CounterVec
	Tokens         *prometheus.CounterVec
	CostUSD        prometheus.Counter
	CircuitOpen    *prometheus.GaugeVec
}

func New() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector())
	reg.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	m := &Metrics{Registry: reg}
	m.Requests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "llm_gateway_requests_total",
		Help: "Chat completion requests handled by the gateway.",
	}, []string{"code", "model"})
	m.Allowed = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_requests_allowed_total",
		Help: "Requests that passed auth and budget checks.",
	})
	m.Limited = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_requests_limited_total",
		Help: "Requests rejected by token or dollar budgets.",
	})
	m.Latency = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "llm_gateway_request_duration_seconds",
		Help:    "Gateway request latency, including provider time.",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
	})
	m.AuthFail = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_auth_failures_total",
		Help: "Requests rejected for missing or invalid API keys.",
	})
	m.CacheHits = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_cache_hits_total",
		Help: "Exact-match prompt cache hits.",
	})
	m.CacheMisses = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_cache_misses_total",
		Help: "Exact-match prompt cache misses.",
	})
	m.Fallbacks = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_fallbacks_total",
		Help: "Requests that succeeded on a fallback provider or model.",
	})
	m.ProviderErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "llm_gateway_provider_errors_total",
		Help: "Provider call failures by provider name.",
	}, []string{"provider"})
	m.Tokens = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "llm_gateway_tokens_total",
		Help: "Tokens billed after provider reconciliation.",
	}, []string{"type"})
	m.CostUSD = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "llm_gateway_cost_usd_total",
		Help: "Estimated dollar cost of completed requests.",
	})
	m.CircuitOpen = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "llm_gateway_circuit_open",
		Help: "1 when a provider target circuit is open.",
	}, []string{"target"})
	reg.MustRegister(
		m.Requests, m.Allowed, m.Limited, m.Latency, m.AuthFail,
		m.CacheHits, m.CacheMisses, m.Fallbacks, m.ProviderErrors,
		m.Tokens, m.CostUSD, m.CircuitOpen,
	)
	return m
}

func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}

func (m *Metrics) Observe(model string, status int, d time.Duration) {
	if model == "" {
		model = "unknown"
	}
	m.Requests.WithLabelValues(strconv.Itoa(status), model).Inc()
	m.Latency.Observe(d.Seconds())
}
