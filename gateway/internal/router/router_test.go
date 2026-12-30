package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/circuit"
	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/avi30ch/llm-gateway/gateway/internal/provider"
)

func TestFallbackAfterPrimaryFailure(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	defer primary.Close()

	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(provider.NewChatResponse("claude", "fallback-ok", provider.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5}))
	}))
	defer fallback.Close()

	reg := provider.NewRegistry(
		provider.NewOpenAI("openai", primary.URL, "", 2*time.Second),
		provider.NewOpenAI("bedrock", fallback.URL, "", 2*time.Second),
	)
	rt := New(reg, circuit.NewGroup(5, time.Second), 0, time.Millisecond)
	res, err := rt.Chat(context.Background(), []policy.Target{
		{Provider: "openai", Model: "gpt-4o-mini", Region: "global"},
		{Provider: "bedrock", Model: "claude", Region: "us-east-1"},
	}, provider.ChatRequest{Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Fallback {
		t.Fatal("expected fallback")
	}
	if provider.ContentOf(res.Response) != "fallback-ok" {
		t.Fatalf("content = %q", provider.ContentOf(res.Response))
	}
}

func TestRetriesTransientErrors(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits < 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(provider.NewChatResponse("gpt", "retried", provider.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2}))
	}))
	defer srv.Close()

	reg := provider.NewRegistry(provider.NewOpenAI("openai", srv.URL, "", 2*time.Second))
	rt := New(reg, circuit.NewGroup(5, time.Second), 2, time.Millisecond)
	res, err := rt.Chat(context.Background(), []policy.Target{
		{Provider: "openai", Model: "gpt", Region: "global"},
	}, provider.ChatRequest{Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	if hits != 2 {
		t.Fatalf("hits = %d", hits)
	}
	if provider.ContentOf(res.Response) != "retried" {
		t.Fatalf("content = %q", provider.ContentOf(res.Response))
	}
}
