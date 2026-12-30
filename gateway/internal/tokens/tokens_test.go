package tokens

import "testing"

func TestEstimatePromptGrowsWithContent(t *testing.T) {
	short := EstimatePrompt([]Message{{Role: "user", Content: "hi"}})
	long := EstimatePrompt([]Message{{Role: "user", Content: "please write a long explanation of token budgets in an API gateway"}})
	if short < 1 {
		t.Fatalf("short estimate should be positive, got %d", short)
	}
	if long <= short {
		t.Fatalf("longer prompt should estimate more tokens: short=%d long=%d", short, long)
	}
}

func TestCostUSDUsesCatalog(t *testing.T) {
	got := CostUSD("gpt-4o-mini", 1_000_000, 1_000_000)
	want := 0.15 + 0.60
	if got < want-0.0001 || got > want+0.0001 {
		t.Fatalf("cost = %v, want %v", got, want)
	}
}

func TestMicrodollarsRoundTrip(t *testing.T) {
	micro := Microdollars(0.012345)
	if micro != 12345 {
		t.Fatalf("micro = %d", micro)
	}
	if USDFromMicro(micro) != 0.012345 {
		t.Fatalf("usd = %v", USDFromMicro(micro))
	}
}
