package budget

import (
	"context"
	"testing"
)

func TestReserveAndReconcileRefundsUnusedTokens(t *testing.T) {
	rdb := testRedis(t)
	tenant := "budget-refund"
	flushTenant(t, rdb, tenant)
	lim := New(rdb)
	p := Policy{TokensPerMinute: 1000, DailyBudgetMicros: 1_000_000, MonthBudgetMicros: 10_000_000}

	res, err := lim.Reserve(context.Background(), tenant, p, 200, 500)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Allowed {
		t.Fatalf("expected reservation to succeed: %+v", res)
	}
	if res.RemainingTokens != 800 {
		t.Fatalf("remaining=%d", res.RemainingTokens)
	}

	if err := lim.Reconcile(context.Background(), tenant, p, 200, 50, 500, 100); err != nil {
		t.Fatal(err)
	}

	res2, err := lim.Reserve(context.Background(), tenant, p, 900, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.Allowed {
		t.Fatalf("refunded tokens should allow a second reservation: %+v", res2)
	}
}

func TestDailyBudgetBlocks(t *testing.T) {
	rdb := testRedis(t)
	tenant := "budget-daily"
	flushTenant(t, rdb, tenant)
	lim := New(rdb)
	p := Policy{TokensPerMinute: 100000, DailyBudgetMicros: 100, MonthBudgetMicros: 1_000_000}

	res, err := lim.Reserve(context.Background(), tenant, p, 10, 80)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Allowed {
		t.Fatal("first reservation should fit in the daily budget")
	}

	res2, err := lim.Reserve(context.Background(), tenant, p, 10, 30)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Allowed || res2.Reason != ReasonDaily {
		t.Fatalf("expected daily budget rejection, got %+v", res2)
	}
}
