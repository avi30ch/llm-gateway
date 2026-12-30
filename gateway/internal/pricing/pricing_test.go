package pricing

import "testing"

func TestCostMicrosKnownModel(t *testing.T) {
	// 1M input tokens of gpt-4o-mini is $0.15 = 150000 micros.
	got := CostMicros("gpt-4o-mini", 1_000_000, 0)
	if got != 150_000 {
		t.Fatalf("got %d", got)
	}
}

func TestLookupFallback(t *testing.T) {
	p := Lookup("unknown-model")
	if p.InputPerMillion != 1.00 {
		t.Fatalf("got %+v", p)
	}
}
