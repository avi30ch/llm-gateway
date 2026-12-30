package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/circuit"
	"github.com/avi30ch/llm-gateway/gateway/internal/openai"
	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/avi30ch/llm-gateway/gateway/internal/providers"
)

type stubProvider struct {
	name  string
	fail  error
	calls int
	text  string
}

func (s *stubProvider) Name() string { return s.name }

func (s *stubProvider) Complete(ctx context.Context, call providers.Call) (providers.Result, error) {
	s.calls++
	if s.fail != nil {
		return providers.Result{}, s.fail
	}
	resp := openai.ChatResponse{
		ID:    "chatcmpl-stub",
		Model: call.Req.Model,
		Choices: []openai.Choice{{
			Message: openai.Message{Role: "assistant", Content: s.text},
		}},
		Usage: openai.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6},
	}
	return providers.Result{Response: resp}, nil
}

func (s *stubProvider) Stream(ctx context.Context, call providers.Call, w providers.StreamWriter) (openai.Usage, error) {
	return openai.Usage{}, errors.New("unused")
}

func TestFallbackOnRetryableError(t *testing.T) {
	primary := &stubProvider{name: "openai", fail: &providers.HTTPError{Status: 503, Message: "down"}}
	backup := &stubProvider{name: "bedrock", text: "from backup"}
	r := New(map[string]providers.Provider{
		"openai":  primary,
		"bedrock": backup,
	}, circuit.NewRegistry(5, time.Second), 1)

	out, err := r.Complete(context.Background(), policy.Route{
		Alias: "gpt-4o-mini",
		Targets: []policy.Target{
			{Provider: "openai", Model: "gpt-4o-mini"},
			{Provider: "bedrock", Model: "anthropic.claude-3-haiku-20240307-v1:0", Region: "us-east-1"},
		},
	}, openai.ChatRequest{Model: "gpt-4o-mini"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Fallback {
		t.Fatal("expected fallback")
	}
	if out.Provider != "bedrock" {
		t.Fatalf("provider=%s", out.Provider)
	}
	if primary.calls != 1 || backup.calls != 1 {
		t.Fatalf("calls primary=%d backup=%d", primary.calls, backup.calls)
	}
}
