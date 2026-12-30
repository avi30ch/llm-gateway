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
	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/avi30ch/llm-gateway/gateway/internal/provider"
	"github.com/avi30ch/llm-gateway/gateway/internal/router"
	"github.com/avi30ch/llm-gateway/gateway/internal/tokens"
	"github.com/redis/go-redis/v9"
)

type Server struct {
	log              *slog.Logger
	store            *policy.Store
	budget           *budget.Budget
	cache            *cache.Store
	router           *router.Router
	metrics          *metrics.Metrics
	rdb              *redis.Client
	defaultMaxTokens int
}

func New(log *slog.Logger, store *policy.Store, b *budget.Budget, c *cache.Store, r *router.Router, m *metrics.Metrics, rdb *redis.Client, defaultMaxTokens int) *Server {
	if defaultMaxTokens <= 0 {
		defaultMaxTokens = 256
	}
	return &Server{
		log:              log,
		store:            store,
		budget:           b,
		cache:            c,
		router:           r,
		metrics:          m,
		rdb:              rdb,
		defaultMaxTokens: defaultMaxTokens,
	}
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

type chatBody struct {
	Model       string             `json:"model"`
	Messages    []provider.Message `json:"messages"`
	MaxTokens   *int               `json:"max_tokens"`
	Temperature *float64           `json:"temperature"`
	TopP        *float64           `json:"top_p"`
	Stop        json.RawMessage    `json:"stop"`
	Stream      bool               `json:"stream"`
	Seed        *int               `json:"seed"`
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	_, pol, status, errBody := s.authenticate(r)
	if status != 0 {
		writeOpenAIError(w, status, errBody, "invalid_request_error")
		return
	}
	data := make([]map[string]any, 0, len(pol.Routes))
	for alias := range pol.Routes {
		data = append(data, map[string]any{
			"id":       alias,
			"object":   "model",
			"owned_by": "llm-gateway",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	status := http.StatusOK
	modelLabel := "unknown"
	defer func() {
		s.metrics.Observe(modelLabel, status, time.Since(start))
	}()

	rec, pol, authStatus, authErr := s.authenticate(r)
	if authStatus != 0 {
		status = authStatus
		if authStatus == http.StatusUnauthorized {
			s.metrics.AuthFail.Inc()
		}
		writeOpenAIError(w, status, authErr, "invalid_request_error")
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		status = http.StatusBadRequest
		writeOpenAIError(w, status, "could not read request body", "invalid_request_error")
		return
	}
	var body chatBody
	if err := json.Unmarshal(raw, &body); err != nil {
		status = http.StatusBadRequest
		writeOpenAIError(w, status, "invalid JSON body", "invalid_request_error")
		return
	}
	if len(body.Messages) == 0 {
		status = http.StatusBadRequest
		writeOpenAIError(w, status, "messages is required", "invalid_request_error")
		return
	}
	model := body.Model
	if model == "" {
		model = pol.DefaultModel
	}
	modelLabel = model
	targets := pol.TargetsFor(model)
	if len(targets) == 0 {
		status = http.StatusBadRequest
		writeOpenAIError(w, status, "model is not enabled for this tenant", "invalid_request_error")
		return
	}

	maxTokens := s.defaultMaxTokens
	if body.MaxTokens != nil && *body.MaxTokens > 0 {
		maxTokens = *body.MaxTokens
	}

	promptEst := tokens.EstimatePrompt(toTokenMessages(body.Messages))
	reserveTokens := promptEst + maxTokens
	priceModel := targets[0].Model
	reserveCost := tokens.Microdollars(tokens.EstimateCostUSD(priceModel, promptEst, maxTokens))
	limits := budget.Limits{
		TokensPerMinute:    pol.TokensPerMinute,
		DailyBudgetMicro:   tokens.Microdollars(pol.DailyBudgetUSD),
		MonthlyBudgetMicro: tokens.Microdollars(pol.MonthlyBudgetUSD),
	}

	reservation, err := s.budget.Reserve(r.Context(), rec.TenantID, limits, reserveTokens, reserveCost)
	if err != nil {
		s.log.Error("budget reserve failed", "err", err, "tenant_id", rec.TenantID)
		status = http.StatusServiceUnavailable
		writeOpenAIError(w, status, "budget backend unavailable", "server_error")
		return
	}
	writeBudgetHeaders(w, reservation, limits)
	if !reservation.Allowed {
		s.metrics.Limited.Inc()
		s.store.RecordUsage(r.Context(), rec.TenantID, policy.UsageDelta{Limited: true, LatencyMS: time.Since(start).Milliseconds()})
		status = http.StatusTooManyRequests
		if reservation.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(reservation.RetryAfter))
		}
		writeOpenAIError(w, status, budget.ReasonMessage(reservation.Reason), "rate_limit_error")
		return
	}

	s.metrics.Allowed.Inc()

	cacheReq := cache.Request{
		Model:       model,
		Messages:    mustRaw(body.Messages),
		Temperature: body.Temperature,
		MaxTokens:   body.MaxTokens,
		TopP:        body.TopP,
		Stop:        body.Stop,
		Seed:        body.Seed,
	}
	cacheKey, err := cache.Key(rec.TenantID, cacheReq)
	if err != nil {
		_ = s.budget.Refund(r.Context(), rec.TenantID, limits, reservation)
		status = http.StatusBadRequest
		writeOpenAIError(w, status, "could not normalize request", "invalid_request_error")
		return
	}

	if pol.CacheTTLSeconds > 0 {
		if cached, err := s.cache.Get(r.Context(), cacheKey); err != nil {
			s.log.Warn("cache get failed", "err", err)
		} else if len(cached) > 0 {
			s.metrics.CacheHits.Inc()
			var cachedResp provider.ChatResponse
			_ = json.Unmarshal(cached, &cachedResp)
			// Cache hits still count prompt tokens against TPM, but not provider dollars.
			actualTokens := cachedResp.Usage.PromptTokens
			if actualTokens == 0 {
				actualTokens = promptEst
			}
			_ = s.budget.Reconcile(r.Context(), rec.TenantID, limits, reservation, actualTokens, 0)
			w.Header().Set("X-Cache", "HIT")
			s.store.RecordUsage(r.Context(), rec.TenantID, policy.UsageDelta{
				Allowed:      true,
				CacheHit:     true,
				PromptTokens: actualTokens,
				LatencyMS:    time.Since(start).Milliseconds(),
			})
			if body.Stream {
				status = http.StatusOK
				writeCachedStream(w, cachedResp)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cached)
			return
		}
		s.metrics.CacheMisses.Inc()
		w.Header().Set("X-Cache", "MISS")
	}

	provReq := provider.ChatRequest{
		Model:       model,
		Messages:    body.Messages,
		MaxTokens:   maxTokens,
		Temperature: body.Temperature,
		TopP:        body.TopP,
		Stop:        body.Stop,
		Stream:      body.Stream,
		Seed:        body.Seed,
	}

	if body.Stream {
		status = s.streamChat(w, r, rec.TenantID, pol, limits, reservation, cacheKey, targets, provReq, start)
		return
	}

	result, err := s.router.Chat(r.Context(), targets, provReq)
	if err != nil {
		_ = s.budget.Refund(r.Context(), rec.TenantID, limits, reservation)
		s.log.Error("provider call failed", "err", err, "tenant_id", rec.TenantID)
		status = http.StatusBadGateway
		writeOpenAIError(w, status, "all providers failed", "server_error")
		return
	}

	resp := result.Response
	if resp.Usage.PromptTokens == 0 {
		resp.Usage.PromptTokens = promptEst
	}
	if resp.Usage.CompletionTokens == 0 {
		resp.Usage.CompletionTokens = tokens.EstimateText(provider.ContentOf(resp))
	}
	resp.Usage.TotalTokens = resp.Usage.PromptTokens + resp.Usage.CompletionTokens
	if resp.Model == "" {
		resp.Model = model
	}

	actualTokens := resp.Usage.TotalTokens
	costUSD := tokens.CostUSD(result.Target.Model, resp.Usage.PromptTokens, resp.Usage.CompletionTokens)
	costMicro := tokens.Microdollars(costUSD)
	_ = s.budget.Reconcile(r.Context(), rec.TenantID, limits, reservation, actualTokens, costMicro)

	encoded, _ := json.Marshal(resp)
	if pol.CacheTTLSeconds > 0 {
		_ = s.cache.Set(r.Context(), cacheKey, encoded, time.Duration(pol.CacheTTLSeconds)*time.Second)
	}

	w.Header().Set("X-Provider", result.Target.Provider)
	w.Header().Set("X-Model", result.Target.Model)
	if result.Target.Region != "" {
		w.Header().Set("X-Region", result.Target.Region)
	}
	if result.Fallback {
		w.Header().Set("X-Fallback", "true")
		s.metrics.Fallbacks.Inc()
	} else {
		w.Header().Set("X-Fallback", "false")
	}

	s.metrics.Tokens.WithLabelValues("prompt").Add(float64(resp.Usage.PromptTokens))
	s.metrics.Tokens.WithLabelValues("completion").Add(float64(resp.Usage.CompletionTokens))
	s.metrics.CostUSD.Add(costUSD)
	s.store.RecordUsage(r.Context(), rec.TenantID, policy.UsageDelta{
		Allowed:          true,
		Fallback:         result.Fallback,
		PromptTokens:     resp.Usage.PromptTokens,
		CompletionTokens: resp.Usage.CompletionTokens,
		CostMicro:        costMicro,
		LatencyMS:        time.Since(start).Milliseconds(),
	})

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}

func (s *Server) streamChat(w http.ResponseWriter, r *http.Request, tenantID string, pol *policy.TenantPolicy, limits budget.Limits, reservation budget.Reservation, cacheKey string, targets []policy.Target, req provider.ChatRequest, start time.Time) int {
	flusher, ok := w.(http.Flusher)
	if !ok {
		_ = s.budget.Refund(r.Context(), tenantID, limits, reservation)
		writeOpenAIError(w, http.StatusInternalServerError, "streaming not supported", "server_error")
		return http.StatusInternalServerError
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	id := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	wroteHeader := false
	result, err := s.router.ChatStream(r.Context(), targets, req, func(delta provider.StreamDelta) error {
		if !wroteHeader {
			w.Header().Set("X-Accel-Buffering", "no")
			wroteHeader = true
		}
		chunk := map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   req.Model,
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{"content": delta.Content},
			}},
		}
		if delta.FinishReason != "" {
			chunk["choices"] = []map[string]any{{
				"index":         0,
				"delta":         map[string]any{},
				"finish_reason": delta.FinishReason,
			}}
		}
		payload, _ := json.Marshal(chunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
		flusher.Flush()
		return nil
	})
	if err != nil {
		_ = s.budget.Refund(r.Context(), tenantID, limits, reservation)
		errChunk, _ := json.Marshal(map[string]any{"error": map[string]string{"message": "all providers failed", "type": "server_error"}})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", errChunk)
		_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
		return http.StatusBadGateway
	}

	resp := result.Response
	if resp.Usage.TotalTokens == 0 {
		resp.Usage.PromptTokens = tokens.EstimatePrompt(toTokenMessages(req.Messages))
		resp.Usage.CompletionTokens = tokens.EstimateText(provider.ContentOf(resp))
		resp.Usage.TotalTokens = resp.Usage.PromptTokens + resp.Usage.CompletionTokens
	}
	costUSD := tokens.CostUSD(result.Target.Model, resp.Usage.PromptTokens, resp.Usage.CompletionTokens)
	costMicro := tokens.Microdollars(costUSD)
	_ = s.budget.Reconcile(r.Context(), tenantID, limits, reservation, resp.Usage.TotalTokens, costMicro)
	if pol.CacheTTLSeconds > 0 {
		encoded, _ := json.Marshal(resp)
		_ = s.cache.Set(r.Context(), cacheKey, encoded, time.Duration(pol.CacheTTLSeconds)*time.Second)
	}
	if result.Fallback {
		s.metrics.Fallbacks.Inc()
	}
	s.metrics.Tokens.WithLabelValues("prompt").Add(float64(resp.Usage.PromptTokens))
	s.metrics.Tokens.WithLabelValues("completion").Add(float64(resp.Usage.CompletionTokens))
	s.metrics.CostUSD.Add(costUSD)
	s.store.RecordUsage(r.Context(), tenantID, policy.UsageDelta{
		Allowed:          true,
		Fallback:         result.Fallback,
		PromptTokens:     resp.Usage.PromptTokens,
		CompletionTokens: resp.Usage.CompletionTokens,
		CostMicro:        costMicro,
		LatencyMS:        time.Since(start).Milliseconds(),
	})
	_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()
	return http.StatusOK
}

func (s *Server) authenticate(r *http.Request) (*policy.APIKeyRecord, *policy.TenantPolicy, int, string) {
	rawKey := auth.ExtractAPIKey(r)
	if rawKey == "" {
		return nil, nil, http.StatusUnauthorized, "missing API key"
	}
	rec, err := s.store.LookupKey(r.Context(), auth.HashKey(rawKey))
	if err != nil {
		s.log.Error("api key lookup failed", "err", err)
		return nil, nil, http.StatusServiceUnavailable, "auth backend unavailable"
	}
	if rec == nil || rec.Status != "active" {
		return nil, nil, http.StatusUnauthorized, "invalid API key"
	}
	pol, err := s.store.LookupPolicy(r.Context(), rec.TenantID)
	if err != nil {
		s.log.Error("policy lookup failed", "err", err, "tenant_id", rec.TenantID)
		return nil, nil, http.StatusServiceUnavailable, "policy backend unavailable"
	}
	if pol == nil {
		return nil, nil, http.StatusForbidden, "tenant has no policy"
	}
	if !pol.Enabled {
		return nil, nil, http.StatusForbidden, "tenant is disabled"
	}
	return rec, pol, 0, ""
}

func writeCachedStream(w http.ResponseWriter, resp provider.ChatResponse) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	content := provider.ContentOf(&resp)
	chunk := map[string]any{
		"id":      resp.ID,
		"object":  "chat.completion.chunk",
		"created": resp.Created,
		"model":   resp.Model,
		"choices": []map[string]any{{
			"index": 0,
			"delta": map[string]any{"role": "assistant", "content": content},
		}},
	}
	payload, _ := json.Marshal(chunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
	_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func writeBudgetHeaders(w http.ResponseWriter, r budget.Reservation, limits budget.Limits) {
	if limits.TokensPerMinute > 0 {
		w.Header().Set("X-RateLimit-Limit-Tokens", strconv.Itoa(limits.TokensPerMinute))
		w.Header().Set("X-RateLimit-Remaining-Tokens", strconv.Itoa(r.TPMRemaining))
	}
	if limits.DailyBudgetMicro > 0 {
		w.Header().Set("X-Budget-Remaining-Daily-USD", fmt.Sprintf("%.6f", tokens.USDFromMicro(r.DailyRemaining)))
	}
	if limits.MonthlyBudgetMicro > 0 {
		w.Header().Set("X-Budget-Remaining-Monthly-USD", fmt.Sprintf("%.6f", tokens.USDFromMicro(r.MonthlyRemaining)))
	}
}

func writeOpenAIError(w http.ResponseWriter, status int, message, typ string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"message": message,
			"type":    typ,
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func toTokenMessages(msgs []provider.Message) []tokens.Message {
	out := make([]tokens.Message, len(msgs))
	for i, m := range msgs {
		out[i] = tokens.Message{Role: m.Role, Content: m.Content}
	}
	return out
}

func mustRaw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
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
