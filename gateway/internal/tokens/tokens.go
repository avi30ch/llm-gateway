package tokens

import (
	"unicode/utf8"

	"github.com/avi30ch/llm-gateway/gateway/internal/openai"
)

// Estimate is a cheap stand-in for a real tokenizer. It is used to reserve
// budget before the provider call. Actual usage from the provider replaces it.
func EstimateText(s string) int {
	if s == "" {
		return 0
	}
	n := utf8.RuneCountInString(s)
	tokens := (n + 3) / 4
	if tokens < 1 {
		return 1
	}
	return tokens
}

func EstimateMessages(messages []openai.Message) int {
	total := 2
	for _, m := range messages {
		total += 4
		total += EstimateText(m.Role)
		total += EstimateText(m.Content)
		if m.Name != "" {
			total += EstimateText(m.Name)
		}
	}
	if total < 1 {
		return 1
	}
	return total
}

func EstimateCompletion(maxTokens *int) int {
	if maxTokens != nil && *maxTokens > 0 {
		if *maxTokens > 1024 {
			return 1024
		}
		return *maxTokens
	}
	return 256
}

func EstimateRequest(req openai.ChatRequest) (prompt, completion, total int) {
	prompt = EstimateMessages(req.Messages)
	completion = EstimateCompletion(req.MaxTokens)
	return prompt, completion, prompt + completion
}
