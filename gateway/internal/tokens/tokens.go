package tokens

import (
	"strings"
	"unicode/utf8"
)

// Message is the subset of a chat message used for token estimates.
type Message struct {
	Role    string
	Content string
}

// Price is USD per 1 million tokens.
type Price struct {
	InputPerMillion  float64
	OutputPerMillion float64
}

// Catalog is a small static price list. Unknown models fall back to a conservative default.
var Catalog = map[string]Price{
	"gpt-4o-mini":                            {InputPerMillion: 0.15, OutputPerMillion: 0.60},
	"gpt-4o":                                 {InputPerMillion: 2.50, OutputPerMillion: 10.00},
	"gpt-4.1-mini":                           {InputPerMillion: 0.40, OutputPerMillion: 1.60},
	"anthropic.claude-3-haiku-20240307-v1:0": {InputPerMillion: 0.25, OutputPerMillion: 1.25},
	"anthropic.claude-3-5-haiku-20241022-v1:0":  {InputPerMillion: 0.80, OutputPerMillion: 4.00},
	"anthropic.claude-3-5-sonnet-20241022-v2:0": {InputPerMillion: 3.00, OutputPerMillion: 15.00},
	"claude-3-haiku":    {InputPerMillion: 0.25, OutputPerMillion: 1.25},
	"claude-3-5-sonnet": {InputPerMillion: 3.00, OutputPerMillion: 15.00},
}

var defaultPrice = Price{InputPerMillion: 1.00, OutputPerMillion: 3.00}

// EstimatePrompt returns a cheap token count used before the provider call.
// It is not a BPE tokenizer. Four UTF-8 bytes per token plus a small per-message
// overhead is close enough to reserve budget without shipping a vocab file.
func EstimatePrompt(messages []Message) int {
	n := 3
	for _, m := range messages {
		n += 4
		n += estimateText(m.Role)
		n += estimateText(m.Content)
	}
	if n < 1 {
		return 1
	}
	return n
}

func EstimateText(s string) int {
	return estimateText(s)
}

func estimateText(s string) int {
	if s == "" {
		return 0
	}
	// Count runes so multi-byte characters are not over-counted as tokens.
	runes := utf8.RuneCountInString(s)
	bytes := len(s)
	n := (bytes + 3) / 4
	if runes > n {
		n = (runes + 3) / 4
	}
	if n < 1 {
		return 1
	}
	return n
}

func PriceFor(model string) Price {
	if p, ok := Catalog[model]; ok {
		return p
	}
	lower := strings.ToLower(model)
	for name, p := range Catalog {
		if strings.Contains(lower, strings.ToLower(name)) {
			return p
		}
	}
	return defaultPrice
}

// CostUSD returns the dollar cost of a completed call.
func CostUSD(model string, promptTokens, completionTokens int) float64 {
	p := PriceFor(model)
	return (float64(promptTokens)*p.InputPerMillion + float64(completionTokens)*p.OutputPerMillion) / 1_000_000
}

// Microdollars stores money as integer millionths of a dollar so Redis math stays exact.
func Microdollars(usd float64) int64 {
	if usd <= 0 {
		return 0
	}
	return int64(usd*1_000_000 + 0.5)
}

func USDFromMicro(micro int64) float64 {
	return float64(micro) / 1_000_000
}

// EstimateCostUSD reserves prompt tokens plus the requested completion budget.
func EstimateCostUSD(model string, promptTokens, maxTokens int) float64 {
	if maxTokens < 0 {
		maxTokens = 0
	}
	return CostUSD(model, promptTokens, maxTokens)
}
