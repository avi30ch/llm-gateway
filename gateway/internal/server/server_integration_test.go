package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/auth"
	"github.com/avi30ch/llm-gateway/gateway/internal/budget"
	"github.com/avi30ch/llm-gateway/gateway/internal/cache"
	"github.com/avi30ch/llm-gateway/gateway/internal/circuit"
	"github.com/avi30ch/llm-gateway/gateway/internal/metrics"
	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/avi30ch/llm-gateway/gateway/internal/provider"
	"github.com/avi30ch/llm-gateway/gateway/internal/router"
	"github.com/avi30ch/llm-gateway/gateway/internal/server"
	"github.com/redis/go-redis/v9"
)

func TestChatCacheBudgetAndFallback(t *testing.T) {
	rdb := redisClient(t)
	ctx := context.Background()

	var primaryHits, fallbackHits int
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackHits++
		_ = json.NewEncoder(w).Encode(provider.NewChatResponse("claude", "hello from fallback", provider.Usage{
			PromptTokens: 8, CompletionTokens: 4, TotalTokens: 12,
		}))
	}))
	defer fallback.Close()

	rawKey := "integration-test-key"
	hash := auth.HashKey(rawKey)
	tenantID := "tenant-int-1"
	mustSetJSON(t, rdb, "llm:apikey:"+hash, policy.APIKeyRecord{TenantID: tenantID, KeyID: "key-1", Status: "active"})
	mustSetJSON(t, rdb, "llm:tenant:"+tenantID+":policy", policy.TenantPolicy{
		TenantID:         tenantID,
		Enabled:          true,
		TokensPerMinute:  10000,
		DailyBudgetUSD:   10,
		MonthlyBudgetUSD: 100,
		CacheTTLSeconds:  60,
		DefaultModel:     "gpt-4o-mini",
		Routes: map[string][]policy.Target{
			"gpt-4o-mini": {
				{Provider: "openai", Model: "gpt-4o-mini", Region: "global"},
				{Provider: "bedrock", Model: "claude", Region: "us-east-1"},
			},
		},
	})
	t.Cleanup(func() {
		keys, _ := rdb.Keys(ctx, "llm:*"+tenantID+"*").Result()
		keys = append(keys, "llm:apikey:"+hash, "llm:tpm:"+tenantID)
		_ = rdb.Del(ctx, keys...).Err()
	})

	reg := provider.NewRegistry(
		provider.NewOpenAI("openai", primary.URL, "", 2*time.Second),
		provider.NewOpenAI("bedrock", fallback.URL, "", 2*time.Second),
	)
	rt := router.New(reg, circuit.NewGroup(10, time.Second), 0, time.Millisecond)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(log, policy.NewStore(rdb, time.Second), budget.New(rdb), cache.New(rdb), rt, metrics.New(), rdb, 32)
	gw := httptest.NewServer(srv.Handler())
	defer gw.Close()

	resp, err := http.Post(gw.URL+"/v1/chat/completions", "application/json", bytes.NewBufferString(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing key: got %d", resp.StatusCode)
	}

	do := func() *http.Response {
		req, _ := http.NewRequest(http.MethodPost, gw.URL+"/v1/chat/completions", bytes.NewBufferString(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("X-API-Key", rawKey)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	first := do()
	body, _ := io.ReadAll(first.Body)
	_ = first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first chat status %d body %s", first.StatusCode, body)
	}
	if first.Header.Get("X-Fallback") != "true" {
		t.Fatalf("expected fallback header, got %q", first.Header.Get("X-Fallback"))
	}
	if first.Header.Get("X-Cache") != "MISS" {
		t.Fatalf("expected cache miss, got %q", first.Header.Get("X-Cache"))
	}

	second := do()
	_ = second.Body.Close()
	if second.Header.Get("X-Cache") != "HIT" {
		t.Fatalf("expected cache hit, got %q", second.Header.Get("X-Cache"))
	}
	if fallbackHits != 1 {
		t.Fatalf("fallback should be called once, got %d", fallbackHits)
	}
	if primaryHits == 0 {
		t.Fatal("primary should have been attempted")
	}
}

func TestTPMLimitReturns429(t *testing.T) {
	rdb := redisClient(t)
	ctx := context.Background()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(provider.NewChatResponse("gpt", "ok", provider.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6}))
	}))
	defer upstream.Close()

	rawKey := "limit-test-key"
	hash := auth.HashKey(rawKey)
	tenantID := "tenant-limit-1"
	mustSetJSON(t, rdb, "llm:apikey:"+hash, policy.APIKeyRecord{TenantID: tenantID, KeyID: "key-1", Status: "active"})
	mustSetJSON(t, rdb, "llm:tenant:"+tenantID+":policy", policy.TenantPolicy{
		TenantID:        tenantID,
		Enabled:         true,
		TokensPerMinute: 20,
		CacheTTLSeconds: 0,
		DefaultModel:    "gpt-4o-mini",
		Routes: map[string][]policy.Target{
			"gpt-4o-mini": {{Provider: "openai", Model: "gpt-4o-mini"}},
		},
	})
	t.Cleanup(func() {
		_ = rdb.Del(ctx, "llm:apikey:"+hash, "llm:tenant:"+tenantID+":policy", "llm:tpm:"+tenantID).Err()
	})

	reg := provider.NewRegistry(provider.NewOpenAI("openai", upstream.URL, "", 2*time.Second))
	rt := router.New(reg, circuit.NewGroup(10, time.Second), 0, time.Millisecond)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(log, policy.NewStore(rdb, time.Second), budget.New(rdb), cache.New(rdb), rt, metrics.New(), rdb, 16)
	gw := httptest.NewServer(srv.Handler())
	defer gw.Close()

	limited := false
	for i := 0; i < 8; i++ {
		req, _ := http.NewRequest(http.MethodPost, gw.URL+"/v1/chat/completions", bytes.NewBufferString(`{"model":"gpt-4o-mini","max_tokens":16,"messages":[{"role":"user","content":"hello world"}]}`))
		req.Header.Set("Authorization", "Bearer "+rawKey)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("expected a 429 after exhausting the token budget")
	}
}

func redisClient(t *testing.T) *redis.Client {
	t.Helper()
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		addr = "localhost:6379"
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Skipf("redis not available: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func mustSetJSON(t *testing.T, rdb *redis.Client, key string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(context.Background(), key, raw, 0).Err(); err != nil {
		t.Fatal(err)
	}
}
