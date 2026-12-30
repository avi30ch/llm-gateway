package cache

import (
	"encoding/json"
	"testing"
)

func TestNormalizeIgnoresKeyOrder(t *testing.T) {
	a := Request{
		Model:    "gpt-4o-mini",
		Messages: json.RawMessage(`[{"role":"user","content":"hello"}]`),
	}
	b := Request{
		Model:    "gpt-4o-mini",
		Messages: json.RawMessage(`[{"content":"hello","role":"user"}]`),
	}
	ka, err := Key("t1", a)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := Key("t1", b)
	if err != nil {
		t.Fatal(err)
	}
	if ka != kb {
		t.Fatalf("equivalent requests should share a cache key\n%s\n%s", ka, kb)
	}
}

func TestDifferentTenantsDoNotShareKeys(t *testing.T) {
	req := Request{Model: "gpt-4o-mini", Messages: json.RawMessage(`[{"role":"user","content":"hello"}]`)}
	a, _ := Key("tenant-a", req)
	b, _ := Key("tenant-b", req)
	if a == b {
		t.Fatal("cache keys must be tenant scoped")
	}
}
