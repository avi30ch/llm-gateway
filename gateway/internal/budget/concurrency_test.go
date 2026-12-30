package budget

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

func TestConcurrentReserveDoesNotExceedTPM(t *testing.T) {
	rdb := testRedis(t)
	tenant := "tpm-race"
	flushTenant(t, rdb, tenant)
	b := New(rdb)
	limits := Limits{TokensPerMinute: 500}

	const workers = 200
	const cost = 10
	var allowed atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			d, err := b.Reserve(context.Background(), tenant, limits, cost, 0)
			if err != nil {
				t.Errorf("reserve: %v", err)
				return
			}
			if d.Allowed {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()

	got := allowed.Load()
	if got != 50 {
		t.Fatalf("expected exactly 50 reservations of 10 tokens from a 500 TPM bucket, got %d", got)
	}
}
