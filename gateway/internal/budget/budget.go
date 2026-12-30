package budget

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed scripts/reserve.lua
var reserveLua string

//go:embed scripts/reconcile.lua
var reconcileLua string

const (
	ReasonOK      = 0
	ReasonTokens  = 1
	ReasonDaily   = 2
	ReasonMonthly = 3
)

type Policy struct {
	TokensPerMinute   int
	DailyBudgetMicros int64
	MonthBudgetMicros int64
}

type Reservation struct {
	Allowed         bool
	RemainingTokens int
	RetryAfter      int
	ResetUnix       int64
	Limit           int
	DailySpent      int64
	MonthlySpent    int64
	Reason          int
	ReservedTokens  int
	ReservedCost    int64
}

type Limiter struct {
	rdb       *redis.Client
	reserve   *redis.Script
	reconcile *redis.Script
}

func New(rdb *redis.Client) *Limiter {
	return &Limiter{
		rdb:       rdb,
		reserve:   redis.NewScript(reserveLua),
		reconcile: redis.NewScript(reconcileLua),
	}
}

func (l *Limiter) Reserve(ctx context.Context, tenantID string, p Policy, tokens int, costMicros int64) (Reservation, error) {
	if tokens < 1 {
		tokens = 1
	}
	if costMicros < 0 {
		costMicros = 0
	}
	tpm := p.TokensPerMinute
	if tpm < 1 {
		tpm = 1
	}

	now := time.Now().UTC()
	dailyKey, monthlyKey, dailyTTL, monthlyTTL := periodKeys(tenantID, now)

	vals, err := l.reserve.Run(ctx, l.rdb, []string{
		bucketKey(tenantID),
		dailyKey,
		monthlyKey,
	}, tpm, tokens, costMicros, p.DailyBudgetMicros, p.MonthBudgetMicros, dailyTTL, monthlyTTL).Int64Slice()
	if err != nil {
		return Reservation{}, err
	}
	if len(vals) < 8 {
		return Reservation{}, fmt.Errorf("reserve script returned %d values", len(vals))
	}
	return Reservation{
		Allowed:         vals[0] == 1,
		RemainingTokens: int(vals[1]),
		RetryAfter:      int(vals[2]),
		ResetUnix:       vals[3],
		Limit:           int(vals[4]),
		DailySpent:      vals[5],
		MonthlySpent:    vals[6],
		Reason:          int(vals[7]),
		ReservedTokens:  tokens,
		ReservedCost:    costMicros,
	}, nil
}

func (l *Limiter) Reconcile(ctx context.Context, tenantID string, p Policy, reservedTokens int, actualTokens int, reservedCost, actualCost int64) error {
	tpm := p.TokensPerMinute
	if tpm < 1 {
		tpm = 1
	}
	now := time.Now().UTC()
	dailyKey, monthlyKey, dailyTTL, monthlyTTL := periodKeys(tenantID, now)
	_, err := l.reconcile.Run(ctx, l.rdb, []string{
		bucketKey(tenantID),
		dailyKey,
		monthlyKey,
	}, tpm, reservedTokens, actualTokens, reservedCost, actualCost, dailyTTL, monthlyTTL).Result()
	return err
}

func (l *Limiter) Refund(ctx context.Context, tenantID string, p Policy, reserved Reservation) error {
	if !reserved.Allowed {
		return nil
	}
	return l.Reconcile(ctx, tenantID, p, reserved.ReservedTokens, 0, reserved.ReservedCost, 0)
}

func bucketKey(tenantID string) string {
	return "llmgw:tpm:" + tenantID
}

func periodKeys(tenantID string, now time.Time) (daily, monthly string, dailyTTL, monthlyTTL int) {
	daily = fmt.Sprintf("llmgw:cost:%s:day:%s", tenantID, now.Format("2006-01-02"))
	monthly = fmt.Sprintf("llmgw:cost:%s:month:%s", tenantID, now.Format("2006-01"))
	// Keep daily keys for two days and monthly keys for 40 days.
	return daily, monthly, 2 * 24 * 3600, 40 * 24 * 3600
}
