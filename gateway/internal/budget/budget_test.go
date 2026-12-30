package budget

import (
	"context"
	"testing"
)

func TestReserveHonorsTPM(t *testing.T) {
	rdb := testRedis(t)
	tenant := "tpm-basic"
	flushTenant(t, rdb, tenant)
	b := New(rdb)
	limits := Limits{TokensPerMinute: 100, DailyBudgetMicro: 0, MonthlyBudgetMicro: 0}

	first, err := b.Reserve(context.Background(), tenant, limits, 60, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Allowed {
		t.Fatal("first reservation should pass")
	}
	second, err := b.Reserve(context.Background(), tenant, limits, 60, 0)
	if err != nil {
		t.Fatal(err)
	}
	if second.Allowed {
		t.Fatal("second reservation should exceed TPM")
	}
	if second.Reason != ReasonTPM {
		t.Fatalf("reason = %d", second.Reason)
	}
}

func TestReconcileRefundsUnusedTokens(t *testing.T) {
	rdb := testRedis(t)
	tenant := "tpm-refund"
	flushTenant(t, rdb, tenant)
	b := New(rdb)
	limits := Limits{TokensPerMinute: 100}

	res, err := b.Reserve(context.Background(), tenant, limits, 80, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Allowed {
		t.Fatal("reserve should pass")
	}
	if err := b.Reconcile(context.Background(), tenant, limits, res, 20, 0); err != nil {
		t.Fatal(err)
	}
	again, err := b.Reserve(context.Background(), tenant, limits, 70, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Allowed {
		t.Fatal("refunded tokens should be reusable")
	}
}

func TestDailyBudgetBlocks(t *testing.T) {
	rdb := testRedis(t)
	tenant := "daily-budget"
	flushTenant(t, rdb, tenant)
	b := New(rdb)
	limits := Limits{TokensPerMinute: 0, DailyBudgetMicro: 1000, MonthlyBudgetMicro: 0}

	first, err := b.Reserve(context.Background(), tenant, limits, 1, 800)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Allowed {
		t.Fatal("first spend should pass")
	}
	second, err := b.Reserve(context.Background(), tenant, limits, 1, 300)
	if err != nil {
		t.Fatal(err)
	}
	if second.Allowed || second.Reason != ReasonDaily {
		t.Fatalf("expected daily budget block, got %+v", second)
	}
}
