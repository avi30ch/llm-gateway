package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBedrockMockTranslatesAnthropicResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/model/claude/invoke" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_1",
			"content": []map[string]string{{
				"type": "text",
				"text": "claude says hi",
			}},
			"usage": map[string]int{"input_tokens": 11, "output_tokens": 5},
		})
	}))
	defer srv.Close()

	client := NewBedrock(srv.URL, 2*time.Second, true)
	resp, err := client.Chat(context.Background(), Target{Model: "claude", Region: "us-east-1"}, ChatRequest{
		Messages:  []Message{{Role: "system", Content: "be brief"}, {Role: "user", Content: "hi"}},
		MaxTokens: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ContentOf(resp) != "claude says hi" {
		t.Fatalf("content = %q", ContentOf(resp))
	}
	if resp.Usage.PromptTokens != 11 || resp.Usage.CompletionTokens != 5 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}
