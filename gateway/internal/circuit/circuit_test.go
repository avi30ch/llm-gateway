package circuit

import (
	"testing"
	"time"
)

func TestOpensAfterThresholdAndRecovers(t *testing.T) {
	g := NewGroup(2, 20*time.Millisecond)
	now := time.Now()
	g.now = func() time.Time { return now }

	if !g.Allow("openai") {
		t.Fatal("closed circuit should allow")
	}
	g.Failure("openai")
	if !g.Allow("openai") {
		t.Fatal("one failure should not open")
	}
	g.Failure("openai")
	if g.Allow("openai") {
		t.Fatal("circuit should be open")
	}

	now = now.Add(25 * time.Millisecond)
	if !g.Allow("openai") {
		t.Fatal("half-open should allow a probe")
	}
	if g.Allow("openai") {
		t.Fatal("half-open should allow only one probe")
	}
	g.Success("openai")
	if !g.Allow("openai") {
		t.Fatal("success should close the circuit")
	}
}
