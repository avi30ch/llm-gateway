package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/auth"
	"github.com/avi30ch/llm-gateway/gateway/internal/budget"
	"github.com/avi30ch/llm-gateway/gateway/internal/cache"
	"github.com/avi30ch/llm-gateway/gateway/internal/metrics"
	"github.com/avi30ch/llm-gateway/gateway/internal/openai"
	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/avi30ch/llm-gateway/gateway/internal/pricing"
	"github.com/avi30ch/llm-gateway/gateway/internal/router"
	"github.com/avi30ch/llm-gateway/gateway/internal/tokens"
	"github.com/avi30ch/llm-gateway/gateway/internal/usage"
	"github.com/redis/go-redis/v9"
)

type Server struct {
	log     *slog.Logger
	store   *policy.Store
	budget  *budget.Limiter
	cache   *cache.Store
	router  *router.Router
	usage   *usage.Recorder
	metrics *metrics.Metrics
	rdb     *redis.Client
}

func New(log *slog.Logger, store *policy.Store, lim *budget.Limiter, c *cache.Store, rt *router.Router, rec *usage.Recorder, m *metrics.Metrics, rdb *redis.Client) *Server {
	return &Server{log: log, store: store, budget: lim, cache: c, router: rt, usage: rec, metrics: m, rdb: rdb}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.Handle("GET /metrics", s.metrics.Handler())
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("POST /v1/chat/completions", s.handleChat)
	return s.withAccessLog(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.rdb.Ping(ctx).Err(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "redis unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	tenant, pol, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	_ = tenant
	list := openai.ModelList{Object: "list"}
	for _, route := range pol.Routes {
		list.Data = append(list.Data, openai.ModelInfo{ID: route.Alias, Object: "model", OwnedBy: pol.Name})
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	status := http.StatusOK
	cacheLabel := "miss"
	tenantName := "unknown"
	defer func() {
		s.metrics.Observe(tenantName, status, cacheLabel, time.Since(start))
	}()

	_, pol, ok := s.authenticate(w, r)
	if !ok {
		status = http.StatusUnauthorized
		if w.Header().Get("X-Auth-Backend") == "down" {
			status = http.StatusServiceUnavailable
		}
		return
	}
	tenantName = pol.Name

	if !pol.Enabled {
		status = http.StatusForbidden
		writeAPIError(w, status, "tenant is disabled", "permission_error", "tenant_disabled")
		return
	}

	var req openai.ChatRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
		status = http.StatusBadRequest
		writeAPIError(w, status, "invalid JSON body", "invalid_request_error", "invalid_json")
		return
	}
	if len(req.Messages) == 0 {
		status = http.StatusBadRequest
		writeAPIError(w, status, "messages is required", "invalid_request_error", "missing_messages")
		return
	}
	if req.Model == "" {
		req.Model = pol.DefaultModel
	}
	route, found := pol.RouteFor(req.Model)
	if !found {
		status = http.StatusBadRequest
		writeAPIError(w, status, fmt.Sprintf("model %q is not enabled for this tenant", req.Model), "invalid_request_error", "model_not_found")
		return
	}

	if !req.Stream && pol.CacheEnabled {
		if served := s.tryCache(w, r, pol, req, start); served {
			cacheLabel = "hit"
			return
		}
		s.metrics.CacheMisses.Inc()
	}

	promptEst, completionEst, totalEst := tokens.EstimateRequest(req)
	priceModel := req.Model
	if len(route.Targets) > 0 {
		priceModel = route.Targets[0].Model
	}
	reservedCost := pricing.CostMicros(priceModel, promptEst, completionEst)
	bp := budget.Policy{
		TokensPerMinute:   pol.TokensPerMinute,
		DailyBudgetMicros: pricing.USDToMicros(pol.DailyBudgetUSD),
		MonthBudgetMicros: pricing.USDToMicros(pol.MonthlyBudgetUSD),
	}

	reservation, err := s.budget.Reserve(r.Context(), pol.TenantID, bp, totalEst, reservedCost)
	if err != nil {
		s.log.Error("budget reserve failed", "err", err, "tenant_id", pol.TenantID)
		status = http.StatusServiceUnavailable
		writeAPIError(w, status, "budget backend unavailable", "server_error", "budget_unavailable")
		return
	}
	writeBudgetHeaders(w, reservation, pol)
	if !reservation.Allowed {
		status = http.StatusTooManyRequests
		reason := "tokens"
		msg := "token rate limit exceeded"
		if reservation.Reason == budget.ReasonDaily {
			reason = "daily_budget"
			msg = "daily cost budget exceeded"
		} else if reservation.Reason == budget.ReasonMonthly {
			reason = "monthly_budget"
			msg = "monthly cost budget exceeded"
		}
		s.metrics.Limited.WithLabelValues(reason).Inc()
		if reservation.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(reservation.RetryAfter))
		}
		s.usage.Record(r.Context(), usage.Event{TenantID: pol.TenantID, Limited: true, LatencyMS: time.Since(start).Milliseconds()})
		writeAPIError(w, status, msg, "rate_limit_error", reason)
		return
	}

	if req.Stream {
		status = s.streamChat(w, r, pol, bp, reservation, route, req, start)
		return
	}

	outcome, err := s.router.Complete(r.Context(), route, req)
	if err != nil {
		_ = s.budget.Refund(r.Context(), pol.TenantID, bp, reservation)
		s.metrics.ProviderErrors.WithLabelValues("all").Inc()
		s.usage.Record(r.Context(), usage.Event{TenantID: pol.TenantID, Error: true, LatencyMS: time.Since(start).Milliseconds()})
		s.log.Error("all providers failed", "err", err, "tenant_id", pol.TenantID, "model", req.Model)
		status = http.StatusBadGateway
		writeAPIError(w, status, "all providers failed", "server_error", "provider_error")
		return
	}

	actualPrompt := outcome.Usage.PromptTokens
	actualCompletion := outcome.Usage.CompletionTokens
	if actualPrompt == 0 && actualCompletion == 0 {
		actualPrompt, actualCompletion, _ = tokens.EstimateRequest(req)
	}
	actualCost := pricing.CostMicros(outcome.Model, actualPrompt, actualCompletion)
	if err := s.budget.Reconcile(r.Context(), pol.TenantID, bp, reservation.ReservedTokens, actualPrompt+actualCompletion, reservation.ReservedCost, actualCost); err != nil {
		s.log.Warn("budget reconcile failed", "err", err, "tenant_id", pol.TenantID)
	}

	resp := outcome.Result.Response
	resp.Model = req.Model
	if resp.Object == "" {
		resp.Object = "chat.completion"
	}
	if pol.CacheEnabled {
		if key, err := cache.Key(pol.TenantID, req); err == nil {
			if raw, err := cache.EncodeResponse(resp); err == nil {
				ttl := time.Duration(pol.CacheTTLSeconds) * time.Second
				_ = s.cache.Set(r.Context(), key, raw, ttl)
			}
		}
	}

	if outcome.Fallback {
		s.metrics.Fallbacks.Inc()
	}
	s.metrics.Tokens.WithLabelValues("prompt").Add(float64(actualPrompt))
	s.metrics.Tokens.WithLabelValues("completion").Add(float64(actualCompletion))
	s.metrics.CostMicros.Add(float64(actualCost))
	s.usage.Record(r.Context(), usage.Event{
		TenantID:         pol.TenantID,
		Allowed:          true,
		Fallback:         outcome.Fallback,
		PromptTokens:     actualPrompt,
		CompletionTokens: actualCompletion,
		CostMicros:       actualCost,
		LatencyMS:        time.Since(start).Milliseconds(),
	})

	w.Header().Set("X-LLM-Provider", outcome.Provider)
	w.Header().Set("X-LLM-Model", outcome.Model)
	if outcome.Region != "" {
		w.Header().Set("X-LLM-Region", outcome.Region)
	}
	w.Header().Set("X-Cache", "MISS")
	if outcome.Fallback {
		w.Header().Set("X-Fallback", "true")
	} else {
		w.Header().Set("X-Fallback", "false")
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) tryCache(w http.ResponseWriter, r *http.Request, pol *policy.TenantPolicy, req openai.ChatRequest, start time.Time) bool {
	key, err := cache.Key(pol.TenantID, req)
	if err != nil {
		return false
	}
	raw, err := s.cache.Get(r.Context(), key)
	if err != nil || len(raw) == 0 {
		return false
	}
	resp, err := cache.DecodeResponse(raw)
	if err != nil {
		return false
	}
	s.metrics.CacheHits.Inc()
	s.usage.Record(r.Context(), usage.Event{
		TenantID:  pol.TenantID,
		Allowed:   true,
		CacheHit:  true,
		LatencyMS: time.Since(start).Milliseconds(),
	})
	w.Header().Set("X-Cache", "HIT")
	w.Header().Set("X-Fallback", "false")
	writeJSON(w, http.StatusOK, resp)
	return true
}

func (s *Server) streamChat(w http.ResponseWriter, r *http.Request, pol *policy.TenantPolicy, bp budget.Policy, reservation budget.Reservation, route policy.Route, req openai.ChatRequest, start time.Time) int {
	flusher, ok := w.(http.Flusher)
	if !ok {
		_ = s.budget.Refund(r.Context(), pol.TenantID, bp, reservation)
		writeAPIError(w, http.StatusInternalServerError, "streaming not supported", "server_error", "stream_unsupported")
		return http.StatusInternalServerError
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Cache", "MISS")

	sw := &sseWriter{w: w, flusher: flusher}
	outcome, err := s.router.Stream(r.Context(), route, req, sw)
	if err != nil && !sw.started {
		_ = s.budget.Refund(r.Context(), pol.TenantID, bp, reservation)
		s.usage.Record(r.Context(), usage.Event{TenantID: pol.TenantID, Error: true, LatencyMS: time.Since(start).Milliseconds()})
		// Headers already set for SSE; write an error event.
		payload, _ := json.Marshal(openai.ErrorBody{Error: openai.APIError{Message: "all providers failed", Type: "server_error", Code: "provider_error"}})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
		flusher.Flush()
		return http.StatusBadGateway
	}

	actualPrompt := outcome.Usage.PromptTokens
	actualCompletion := outcome.Usage.CompletionTokens
	if actualPrompt+actualCompletion == 0 {
		actualPrompt, actualCompletion, _ = tokens.EstimateRequest(req)
	}
	model := outcome.Model
	if model == "" && len(route.Targets) > 0 {
		model = route.Targets[0].Model
	}
	actualCost := pricing.CostMicros(model, actualPrompt, actualCompletion)
	_ = s.budget.Reconcile(r.Context(), pol.TenantID, bp, reservation.ReservedTokens, actualPrompt+actualCompletion, reservation.ReservedCost, actualCost)

	if outcome.Fallback {
		s.metrics.Fallbacks.Inc()
	}
	s.metrics.Tokens.WithLabelValues("prompt").Add(float64(actualPrompt))
	s.metrics.Tokens.WithLabelValues("completion").Add(float64(actualCompletion))
	s.metrics.CostMicros.Add(float64(actualCost))
	s.usage.Record(r.Context(), usage.Event{
		TenantID:         pol.TenantID,
		Allowed:          true,
		Fallback:         outcome.Fallback,
		Error:            err != nil,
		PromptTokens:     actualPrompt,
		CompletionTokens: actualCompletion,
		CostMicros:       actualCost,
		LatencyMS:        time.Since(start).Milliseconds(),
	})
	if err != nil {
		return http.StatusBadGateway
	}
	return http.StatusOK
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (*policy.APIKeyRecord, *policy.TenantPolicy, bool) {
	rawKey := auth.ExtractAPIKey(r)
	if rawKey == "" {
		s.metrics.AuthFail.Inc()
		writeAPIError(w, http.StatusUnauthorized, "missing API key", "authentication_error", "missing_api_key")
		return nil, nil, false
	}
	rec, err := s.store.LookupKey(r.Context(), auth.HashKey(rawKey))
	if err != nil {
		s.log.Error("api key lookup failed", "err", err)
		w.Header().Set("X-Auth-Backend", "down")
		writeAPIError(w, http.StatusServiceUnavailable, "auth backend unavailable", "server_error", "auth_unavailable")
		return nil, nil, false
	}
	if rec == nil || rec.Status != "active" {
		s.metrics.AuthFail.Inc()
		writeAPIError(w, http.StatusUnauthorized, "invalid API key", "authentication_error", "invalid_api_key")
		return nil, nil, false
	}
	pol, err := s.store.LookupPolicy(r.Context(), rec.TenantID)
	if err != nil {
		s.log.Error("policy lookup failed", "err", err, "tenant_id", rec.TenantID)
		w.Header().Set("X-Auth-Backend", "down")
		writeAPIError(w, http.StatusServiceUnavailable, "policy backend unavailable", "server_error", "policy_unavailable")
		return nil, nil, false
	}
	if pol == nil {
		writeAPIError(w, http.StatusForbidden, "tenant has no policy", "permission_error", "missing_policy")
		return nil, nil, false
	}
	return rec, pol, true
}

func writeBudgetHeaders(w http.ResponseWriter, d budget.Reservation, pol *policy.TenantPolicy) {
	w.Header().Set("X-RateLimit-Limit-Tokens", strconv.Itoa(d.Limit))
	w.Header().Set("X-RateLimit-Remaining-Tokens", strconv.Itoa(d.RemainingTokens))
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(d.ResetUnix, 10))
	if pol.DailyBudgetUSD > 0 {
		remain := pricing.USDToMicros(pol.DailyBudgetUSD) - d.DailySpent
		if remain < 0 {
			remain = 0
		}
		w.Header().Set("X-Budget-Daily-Remaining-USD", fmt.Sprintf("%.6f", pricing.MicrosToUSD(remain)))
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeAPIError(w http.ResponseWriter, status int, message, typ, code string) {
	writeJSON(w, status, openai.ErrorBody{Error: openai.APIError{Message: message, Type: typ, Code: code}})
}

type sseWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	started bool
}

func (s *sseWriter) WriteChunk(chunk openai.StreamChunk) error {
	s.started = true
	raw, err := json.Marshal(chunk)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "data: %s\n\n", raw); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

func (s *sseWriter) WriteDone() error {
	s.started = true
	if _, err := fmt.Fprintf(s.w, "data: [DONE]\n\n"); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) withAccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || r.URL.Path == "/metrics" {
			return
		}
		s.log.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rw.status,
			"duration_ms", time.Since(start).Milliseconds(),
			"remote", r.RemoteAddr,
		)
	})
}
