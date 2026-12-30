package tokens

import (
	"testing"

	"github.com/avi30ch/llm-gateway/gateway/internal/openai"
)

func TestEstimateText(t *testing.T) {
	if EstimateText("") != 0 {
		t.Fatal("empty text should be 0 tokens")
	}
	if EstimateText("abcd") != 1 {
		t.Fatalf("got %d", EstimateText("abcd"))
	}
	if EstimateText("abcde") != 2 {
		t.Fatalf("got %d", EstimateText("abcde"))
	}
}

func TestEstimateRequest(t *testing.T) {
	max := 32
	prompt, completion, total := EstimateRequest(openai.ChatRequest{
		Messages:  []openai.Message{{Role: "user", Content: "hello world"}},
		MaxTokens: &max,
	})
	if prompt < 1 {
		t.Fatal("prompt estimate should be positive")
	}
	if completion != 32 {
		t.Fatalf("completion=%d", completion)
	}
	if total != prompt+completion {
		t.Fatalf("total=%d", total)
	}
}
