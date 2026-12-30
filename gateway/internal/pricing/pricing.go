package pricing

import "strings"

// Price is USD per million tokens.
type Price struct {
	InputPerMillion  float64
	OutputPerMillion float64
}

var table = map[string]Price{
	"gpt-4o-mini":                            {InputPerMillion: 0.15, OutputPerMillion: 0.60},
	"gpt-4o":                                 {InputPerMillion: 2.50, OutputPerMillion: 10.00},
	"gpt-4.1-mini":                           {InputPerMillion: 0.40, OutputPerMillion: 1.60},
	"anthropic.claude-3-haiku-20240307-v1:0": {InputPerMillion: 0.25, OutputPerMillion: 1.25},
	"anthropic.claude-3-5-haiku-20241022-v1:0":  {InputPerMillion: 0.80, OutputPerMillion: 4.00},
	"anthropic.claude-3-5-sonnet-20241022-v2:0": {InputPerMillion: 3.00, OutputPerMillion: 15.00},
	"mock-gpt":    {InputPerMillion: 0.15, OutputPerMillion: 0.60},
	"mock-claude": {InputPerMillion: 0.25, OutputPerMillion: 1.25},
}

var fallback = Price{InputPerMillion: 1.00, OutputPerMillion: 3.00}

func Lookup(model string) Price {
	if p, ok := table[model]; ok {
		return p
	}
	lower := strings.ToLower(model)
	for name, p := range table {
		if strings.Contains(lower, strings.ToLower(name)) {
			return p
		}
	}
	return fallback
}

// CostUSD returns the dollar cost of a completed call.
func CostUSD(model string, promptTokens, completionTokens int) float64 {
	p := Lookup(model)
	return (float64(promptTokens)*p.InputPerMillion + float64(completionTokens)*p.OutputPerMillion) / 1_000_000
}

// CostMicros stores money as integer microdollars so Redis increments stay exact.
func CostMicros(model string, promptTokens, completionTokens int) int64 {
	usd := CostUSD(model, promptTokens, completionTokens)
	micros := int64(usd*1_000_000 + 0.5)
	if micros < 1 && (promptTokens > 0 || completionTokens > 0) {
		return 1
	}
	return micros
}

func MicrosToUSD(micros int64) float64 {
	return float64(micros) / 1_000_000
}

func USDToMicros(usd float64) int64 {
	if usd <= 0 {
		return 0
	}
	return int64(usd*1_000_000 + 0.5)
}
