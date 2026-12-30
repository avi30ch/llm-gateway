package budget

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

func TestConcurrentReserveDoesNotExceedTPM(t *testing.T) {
	rdb := testRedis(t)
	tenant := "budget-race"
	flushTenant(t, rdb, tenant)
	lim := New(rdb)
	p := Policy{TokensPerMinute: 50, DailyBudgetMicros: 0, MonthBudgetMicros: 0}

	const workers = 200
	var allowed atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			d, err := lim.Reserve(context.Background(), tenant, p, 1, 1)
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
		t.Fatalf("expected exactly 50 allowed reservations, got %d", got)
	}
}
