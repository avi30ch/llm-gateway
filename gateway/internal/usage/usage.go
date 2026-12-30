package usage

import (
	"context"

	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/redis/go-redis/v9"
)

type Recorder struct {
	rdb *redis.Client
}

func New(rdb *redis.Client) *Recorder {
	return &Recorder{rdb: rdb}
}

type Event struct {
	TenantID         string
	Allowed          bool
	Limited          bool
	CacheHit         bool
	Fallback         bool
	Error            bool
	PromptTokens     int
	CompletionTokens int
	CostMicros       int64
	LatencyMS        int64
}

func (r *Recorder) Record(ctx context.Context, ev Event) {
	pipe := r.rdb.Pipeline()
	pipe.Incr(ctx, policy.UsageKey(ev.TenantID, "requests"))
	if ev.Allowed {
		pipe.Incr(ctx, policy.UsageKey(ev.TenantID, "allowed"))
	}
	if ev.Limited {
		pipe.Incr(ctx, policy.UsageKey(ev.TenantID, "limited"))
	}
	if ev.CacheHit {
		pipe.Incr(ctx, policy.UsageKey(ev.TenantID, "cache_hits"))
	}
	if ev.Fallback {
		pipe.Incr(ctx, policy.UsageKey(ev.TenantID, "fallbacks"))
	}
	if ev.Error {
		pipe.Incr(ctx, policy.UsageKey(ev.TenantID, "errors"))
	}
	if ev.PromptTokens > 0 {
		pipe.IncrBy(ctx, policy.UsageKey(ev.TenantID, "prompt_tokens"), int64(ev.PromptTokens))
	}
	if ev.CompletionTokens > 0 {
		pipe.IncrBy(ctx, policy.UsageKey(ev.TenantID, "completion_tokens"), int64(ev.CompletionTokens))
	}
	if ev.CostMicros > 0 {
		pipe.IncrBy(ctx, policy.UsageKey(ev.TenantID, "cost_micros"), ev.CostMicros)
	}
	if ev.LatencyMS > 0 {
		pipe.IncrBy(ctx, policy.UsageKey(ev.TenantID, "latency_ms_sum"), ev.LatencyMS)
		pipe.Incr(ctx, policy.UsageKey(ev.TenantID, "latency_count"))
	}
	_, _ = pipe.Exec(ctx)
}
