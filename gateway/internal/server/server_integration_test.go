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
	"sync/atomic"
	"testing"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/auth"
	"github.com/avi30ch/llm-gateway/gateway/internal/budget"
	"github.com/avi30ch/llm-gateway/gateway/internal/cache"
	"github.com/avi30ch/llm-gateway/gateway/internal/circuit"
	"github.com/avi30ch/llm-gateway/gateway/internal/metrics"
	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/avi30ch/llm-gateway/gateway/internal/providers"
	"github.com/avi30ch/llm-gateway/gateway/internal/router"
	"github.com/avi30ch/llm-gateway/gateway/internal/server"
	"github.com/avi30ch/llm-gateway/gateway/internal/usage"
	"github.com/redis/go-redis/v9"
)

func TestChatCompletionsCacheBudgetAndFallback(t *testing.T) {
	rdb := redisClient(t)
	ctx := context.Background()

	var openaiCalls atomic.Int64
	openai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openaiCalls.Add(1)
		if r.Header.Get("X-Force-Fail") == "1" || os.Getenv("TEST_OPENAI_FAIL") == "1" {
			http.Error(w, "nope", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-test", "object": "chat.completion", "created": 1, "model": "gpt-4o-mini",
			"choices": []map[string]any{{
				"index": 0, "message": map[string]string{"role": "assistant", "content": "hello from openai"}, "finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 8, "completion_tokens": 4, "total_tokens": 12},
		})
	}))
	defer openai.Close()

	bedrock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_test", "content": []map[string]string{{"type": "text", "text": "hello from bedrock"}},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 8, "output_tokens": 4},
		})
	}))
	defer bedrock.Close()

	rawKey := "integration-test-key"
	hash := auth.HashKey(rawKey)
	tenantID := "tenant-int-1"
	mustSetJSON(t, rdb, "llmgw:apikey:"+hash, policy.APIKeyRecord{TenantID: tenantID, KeyID: "key-1", Status: "active"})
	mustSetJSON(t, rdb, "llmgw:tenant:"+tenantID+":policy", policy.TenantPolicy{
		TenantID:         tenantID,
		Name:             "int",
		Enabled:          true,
		TokensPerMinute:  100000,
		DailyBudgetUSD:   50,
		MonthlyBudgetUSD: 500,
		CacheEnabled:     true,
		CacheTTLSeconds:  60,
		DefaultModel:     "gpt-4o-mini",
		Routes: []policy.Route{{
			Alias: "gpt-4o-mini",
			Targets: []policy.Target{
				{Provider: "openai", Model: "gpt-4o-mini"},
				{Provider: "bedrock", Model: "anthropic.claude-3-haiku-20240307-v1:0", Region: "us-east-1"},
			},
		}},
	})
	t.Cleanup(func() {
		keys, _ := rdb.Keys(ctx, "llmgw:*").Result()
		if len(keys) > 0 {
			_ = rdb.Del(ctx, keys...).Err()
		}
	})

	bedrockClient, err := providers.NewBedrock(bedrock.URL, "us-east-1", 2*time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(map[string]providers.Provider{
		"openai":  providers.NewOpenAI("openai", openai.URL, "", 2*time.Second),
		"bedrock": bedrockClient,
	}, circuit.NewRegistry(5, time.Second), 1)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(log, policy.NewStore(rdb, time.Second), budget.New(rdb), cache.New(rdb), rt, usage.New(rdb), metrics.New(), rdb)
	gw := httptest.NewServer(srv.Handler())
	defer gw.Close()

	body := []byte(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello cache"}]}`)
	resp := post(t, gw.URL+"/v1/chat/completions", rawKey, body)
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d body=%s", resp.StatusCode, readBody(resp))
	}
	if resp.Header.Get("X-Cache") != "MISS" {
		t.Fatalf("expected cache miss, got %s", resp.Header.Get("X-Cache"))
	}
	_ = resp.Body.Close()

	resp = post(t, gw.URL+"/v1/chat/completions", rawKey, body)
	if resp.StatusCode != 200 {
		t.Fatalf("cached status=%d", resp.StatusCode)
	}
	if resp.Header.Get("X-Cache") != "HIT" {
		t.Fatalf("expected cache hit, got %s", resp.Header.Get("X-Cache"))
	}
	_ = resp.Body.Close()
	if openaiCalls.Load() != 1 {
		t.Fatalf("cache hit should skip the provider, calls=%d", openaiCalls.Load())
	}

	hits, _ := rdb.Get(ctx, "llmgw:usage:"+tenantID+":cache_hits").Int()
	if hits < 1 {
		t.Fatalf("expected cache hit usage, got %d", hits)
	}
}

func TestFallbackWhenPrimaryFails(t *testing.T) {
	rdb := redisClient(t)
	ctx := context.Background()

	openai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer openai.Close()
	bedrock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_fb", "content": []map[string]string{{"type": "text", "text": "fallback ok"}},
			"usage": map[string]int{"input_tokens": 5, "output_tokens": 3},
		})
	}))
	defer bedrock.Close()

	rawKey := "fallback-key"
	tenantID := "tenant-fb-1"
	mustSetJSON(t, rdb, "llmgw:apikey:"+auth.HashKey(rawKey), policy.APIKeyRecord{TenantID: tenantID, KeyID: "k", Status: "active"})
	mustSetJSON(t, rdb, "llmgw:tenant:"+tenantID+":policy", policy.TenantPolicy{
		TenantID: tenantID, Name: "fb", Enabled: true, TokensPerMinute: 100000,
		DailyBudgetUSD: 50, MonthlyBudgetUSD: 500, CacheEnabled: false, DefaultModel: "gpt-4o-mini",
		Routes: []policy.Route{{
			Alias: "gpt-4o-mini",
			Targets: []policy.Target{
				{Provider: "openai", Model: "gpt-4o-mini"},
				{Provider: "bedrock", Model: "claude", Region: "us-west-2"},
			},
		}},
	})
	t.Cleanup(func() {
		keys, _ := rdb.Keys(ctx, "llmgw:*").Result()
		if len(keys) > 0 {
			_ = rdb.Del(ctx, keys...).Err()
		}
	})

	bedrockClient, _ := providers.NewBedrock(bedrock.URL, "us-east-1", 2*time.Second, false)
	rt := router.New(map[string]providers.Provider{
		"openai":  providers.NewOpenAI("openai", openai.URL, "", 2*time.Second),
		"bedrock": bedrockClient,
	}, circuit.NewRegistry(5, time.Second), 1)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(log, policy.NewStore(rdb, time.Second), budget.New(rdb), cache.New(rdb), rt, usage.New(rdb), metrics.New(), rdb)
	gw := httptest.NewServer(srv.Handler())
	defer gw.Close()

	resp := post(t, gw.URL+"/v1/chat/completions", rawKey, []byte(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"please fallback"}]}`))
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d body=%s", resp.StatusCode, readBody(resp))
	}
	if resp.Header.Get("X-Fallback") != "true" {
		t.Fatalf("expected fallback header, got %s", resp.Header.Get("X-Fallback"))
	}
	if resp.Header.Get("X-LLM-Provider") != "bedrock" {
		t.Fatalf("provider=%s", resp.Header.Get("X-LLM-Provider"))
	}
}

func TestTokenLimitReturns429(t *testing.T) {
	rdb := redisClient(t)
	ctx := context.Background()
	openai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "x", "choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": "ok"}}},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 2, "total_tokens": 6},
		})
	}))
	defer openai.Close()

	rawKey := "limit-key"
	tenantID := "tenant-limit-1"
	mustSetJSON(t, rdb, "llmgw:apikey:"+auth.HashKey(rawKey), policy.APIKeyRecord{TenantID: tenantID, KeyID: "k", Status: "active"})
	mustSetJSON(t, rdb, "llmgw:tenant:"+tenantID+":policy", policy.TenantPolicy{
		TenantID: tenantID, Name: "lim", Enabled: true, TokensPerMinute: 5,
		DailyBudgetUSD: 50, MonthlyBudgetUSD: 500, CacheEnabled: false, DefaultModel: "gpt-4o-mini",
		Routes: []policy.Route{{Alias: "gpt-4o-mini", Targets: []policy.Target{{Provider: "openai", Model: "gpt-4o-mini"}}}},
	})
	t.Cleanup(func() {
		keys, _ := rdb.Keys(ctx, "llmgw:*").Result()
		if len(keys) > 0 {
			_ = rdb.Del(ctx, keys...).Err()
		}
	})

	rt := router.New(map[string]providers.Provider{
		"openai": providers.NewOpenAI("openai", openai.URL, "", 2*time.Second),
	}, circuit.NewRegistry(5, time.Second), 1)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(log, policy.NewStore(rdb, time.Second), budget.New(rdb), cache.New(rdb), rt, usage.New(rdb), metrics.New(), rdb)
	gw := httptest.NewServer(srv.Handler())
	defer gw.Close()

	body := []byte(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"this prompt is long enough to exceed five tokens easily"}],"max_tokens":16}`)
	resp := post(t, gw.URL+"/v1/chat/completions", rawKey, body)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 429 {
		t.Fatalf("expected 429, got %d body=%s", resp.StatusCode, readBody(resp))
	}
}

func post(t *testing.T, url, key string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func readBody(resp *http.Response) string {
	b, _ := io.ReadAll(resp.Body)
	return string(b)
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
