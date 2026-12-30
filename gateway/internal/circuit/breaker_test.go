package circuit

import (
	"testing"
	"time"
)

func TestOpensAfterThresholdAndHalfOpens(t *testing.T) {
	r := NewRegistry(2, 20*time.Millisecond)
	key := Key("openai", "")

	if !r.Allow(key) {
		t.Fatal("closed circuit should allow")
	}
	r.Failure(key)
	if r.State(key) != Closed {
		t.Fatal("one failure should not open")
	}
	r.Failure(key)
	if r.State(key) != Open {
		t.Fatal("threshold failures should open")
	}
	if r.Allow(key) {
		t.Fatal("open circuit should reject")
	}

	time.Sleep(25 * time.Millisecond)
	if !r.Allow(key) {
		t.Fatal("half-open should allow a probe")
	}
	if r.Allow(key) {
		t.Fatal("half-open should allow only one probe")
	}
	r.Success(key)
	if r.State(key) != Closed {
		t.Fatal("success should close the circuit")
	}
}
