package cache

import (
	"testing"

	"github.com/avi30ch/llm-gateway/gateway/internal/openai"
)

func TestKeyStableAndTenantScoped(t *testing.T) {
	req := openai.ChatRequest{
		Model:    "gpt-4o-mini",
		Messages: []openai.Message{{Role: "user", Content: "hello"}},
	}
	a, err := Key("tenant-a", req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Key("tenant-a", req)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("same request should hash to the same key")
	}
	c, err := Key("tenant-b", req)
	if err != nil {
		t.Fatal(err)
	}
	if a == c {
		t.Fatal("different tenants must not share a cache key")
	}

	req.Stream = true
	d, err := Key("tenant-a", req)
	if err != nil {
		t.Fatal(err)
	}
	if a != d {
		t.Fatal("stream flag should not change the exact-match key")
	}
}
