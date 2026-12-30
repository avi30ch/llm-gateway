package budget

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	ReasonOK      = 0
	ReasonTPM     = 1
	ReasonDaily   = 2
	ReasonMonthly = 3
)

//go:embed scripts/reserve.lua
var reserveLua string

//go:embed scripts/reconcile.lua
var reconcileLua string

type Limits struct {
	TokensPerMinute    int
	DailyBudgetMicro   int64
	MonthlyBudgetMicro int64
}

type Reservation struct {
	Allowed          bool
	Reason           int
	TPMRemaining     int
	DailyRemaining   int64
	MonthlyRemaining int64
	RetryAfter       int
	TokensReserved   int
	CostReserved     int64
	DayKey           string
	MonthKey         string
}

type Budget struct {
	rdb       *redis.Client
	reserve   *redis.Script
	reconcile *redis.Script
}

func New(rdb *redis.Client) *Budget {
	return &Budget{
		rdb:       rdb,
		reserve:   redis.NewScript(reserveLua),
		reconcile: redis.NewScript(reconcileLua),
	}
}

func (b *Budget) Reserve(ctx context.Context, tenantID string, limits Limits, tokens int, costMicro int64) (Reservation, error) {
	if tokens < 1 {
		tokens = 1
	}
	dayKey, monthKey := periodKeys(tenantID, time.Now().UTC())
	vals, err := b.reserve.Run(ctx, b.rdb, []string{
		tpmKey(tenantID),
		dayKey,
		monthKey,
	}, tokens, costMicro, limits.TokensPerMinute, limits.DailyBudgetMicro, limits.MonthlyBudgetMicro).Int64Slice()
	if err != nil {
		return Reservation{}, err
	}
	if len(vals) < 6 {
		return Reservation{}, fmt.Errorf("unexpected reserve reply")
	}
	return Reservation{
		Allowed:          vals[0] == 1,
		Reason:           int(vals[1]),
		TPMRemaining:     int(vals[2]),
		DailyRemaining:   vals[3],
		MonthlyRemaining: vals[4],
		RetryAfter:       int(vals[5]),
		TokensReserved:   tokens,
		CostReserved:     costMicro,
		DayKey:           dayKey,
		MonthKey:         monthKey,
	}, nil
}

func (b *Budget) Reconcile(ctx context.Context, tenantID string, limits Limits, reserved Reservation, actualTokens int, actualCostMicro int64) error {
	tokenDelta := actualTokens - reserved.TokensReserved
	costDelta := actualCostMicro - reserved.CostReserved
	dayKey := reserved.DayKey
	monthKey := reserved.MonthKey
	if dayKey == "" || monthKey == "" {
		dayKey, monthKey = periodKeys(tenantID, time.Now().UTC())
	}
	_, err := b.reconcile.Run(ctx, b.rdb, []string{
		tpmKey(tenantID),
		dayKey,
		monthKey,
	}, tokenDelta, costDelta, limits.TokensPerMinute).Result()
	return err
}

func (b *Budget) Refund(ctx context.Context, tenantID string, limits Limits, reserved Reservation) error {
	return b.Reconcile(ctx, tenantID, limits, reserved, 0, 0)
}

func tpmKey(tenantID string) string {
	return "llm:tpm:" + tenantID
}

func periodKeys(tenantID string, now time.Time) (string, string) {
	day := now.Format("20060102")
	month := now.Format("200601")
	return "llm:budget:" + tenantID + ":day:" + day, "llm:budget:" + tenantID + ":month:" + month
}

func ReasonMessage(reason int) string {
	switch reason {
	case ReasonTPM:
		return "tokens per minute limit exceeded"
	case ReasonDaily:
		return "daily dollar budget exceeded"
	case ReasonMonthly:
		return "monthly dollar budget exceeded"
	default:
		return "budget exceeded"
	}
}
