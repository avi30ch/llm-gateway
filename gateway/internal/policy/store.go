package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	apiKeyPrefix  = "llm:apikey:"
	policyPrefix  = "llm:tenant:"
	metricsPrefix = "llm:metrics:"
)

type APIKeyRecord struct {
	TenantID string `json:"tenant_id"`
	KeyID    string `json:"key_id"`
	Status   string `json:"status"`
}

type Target struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Region   string `json:"region"`
}

type TenantPolicy struct {
	TenantID         string              `json:"tenant_id"`
	Name             string              `json:"name"`
	Enabled          bool                `json:"enabled"`
	TokensPerMinute  int                 `json:"tokens_per_minute"`
	DailyBudgetUSD   float64             `json:"daily_budget_usd"`
	MonthlyBudgetUSD float64             `json:"monthly_budget_usd"`
	CacheTTLSeconds  int                 `json:"cache_ttl_seconds"`
	DefaultModel     string              `json:"default_model"`
	Routes           map[string][]Target `json:"routes"`
}

type cacheItem struct {
	expires time.Time
	key     *APIKeyRecord
	policy  *TenantPolicy
}

// Store looks up API keys and tenant policies in Redis, with a short in-process cache.
type Store struct {
	rdb  *redis.Client
	ttl  time.Duration
	mu   sync.RWMutex
	keys map[string]cacheItem
	pols map[string]cacheItem
}

func NewStore(rdb *redis.Client, ttl time.Duration) *Store {
	return &Store{
		rdb:  rdb,
		ttl:  ttl,
		keys: make(map[string]cacheItem),
		pols: make(map[string]cacheItem),
	}
}

func (s *Store) LookupKey(ctx context.Context, hash string) (*APIKeyRecord, error) {
	if rec := s.cachedKey(hash); rec != nil {
		return rec, nil
	}

	raw, err := s.rdb.Get(ctx, apiKeyPrefix+hash).Bytes()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var rec APIKeyRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("decode api key: %w", err)
	}
	s.putKey(hash, rec)
	return &rec, nil
}

func (s *Store) LookupPolicy(ctx context.Context, tenantID string) (*TenantPolicy, error) {
	if p := s.cachedPolicy(tenantID); p != nil {
		return p, nil
	}

	raw, err := s.rdb.Get(ctx, policyPrefix+tenantID+":policy").Bytes()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var p TenantPolicy
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("decode policy: %w", err)
	}
	s.putPolicy(tenantID, p)
	return &p, nil
}

type UsageDelta struct {
	Allowed          bool
	Limited          bool
	CacheHit         bool
	Fallback         bool
	PromptTokens     int
	CompletionTokens int
	CostMicro        int64
	LatencyMS        int64
}

func (s *Store) RecordUsage(ctx context.Context, tenantID string, d UsageDelta) {
	pipe := s.rdb.Pipeline()
	pipe.Incr(ctx, metricsPrefix+tenantID+":requests")
	if d.Allowed {
		pipe.Incr(ctx, metricsPrefix+tenantID+":allowed")
	}
	if d.Limited {
		pipe.Incr(ctx, metricsPrefix+tenantID+":limited")
	}
	if d.CacheHit {
		pipe.Incr(ctx, metricsPrefix+tenantID+":cache_hits")
	} else if d.Allowed {
		pipe.Incr(ctx, metricsPrefix+tenantID+":cache_misses")
	}
	if d.Fallback {
		pipe.Incr(ctx, metricsPrefix+tenantID+":fallbacks")
	}
	if d.PromptTokens > 0 {
		pipe.IncrBy(ctx, metricsPrefix+tenantID+":prompt_tokens", int64(d.PromptTokens))
	}
	if d.CompletionTokens > 0 {
		pipe.IncrBy(ctx, metricsPrefix+tenantID+":completion_tokens", int64(d.CompletionTokens))
	}
	if d.CostMicro > 0 {
		pipe.IncrBy(ctx, metricsPrefix+tenantID+":cost_microdollars", d.CostMicro)
	}
	if d.LatencyMS > 0 {
		pipe.IncrBy(ctx, metricsPrefix+tenantID+":latency_ms_sum", d.LatencyMS)
		pipe.Incr(ctx, metricsPrefix+tenantID+":latency_count")
	}
	_, _ = pipe.Exec(ctx)
}

func (s *Store) InvalidateTenant(tenantID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pols, tenantID)
	s.keys = make(map[string]cacheItem)
}

func (s *Store) InvalidateAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = make(map[string]cacheItem)
	s.pols = make(map[string]cacheItem)
}

func (s *Store) cachedKey(hash string) *APIKeyRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	item, ok := s.keys[hash]
	if !ok || time.Now().After(item.expires) || item.key == nil {
		return nil
	}
	cp := *item.key
	return &cp
}

func (s *Store) cachedPolicy(tenantID string) *TenantPolicy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	item, ok := s.pols[tenantID]
	if !ok || time.Now().After(item.expires) || item.policy == nil {
		return nil
	}
	cp := *item.policy
	return &cp
}

func (s *Store) putKey(hash string, rec APIKeyRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys[hash] = cacheItem{expires: time.Now().Add(s.ttl), key: &rec}
}

func (s *Store) putPolicy(tenantID string, p TenantPolicy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pols[tenantID] = cacheItem{expires: time.Now().Add(s.ttl), policy: &p}
}

func (p *TenantPolicy) TargetsFor(model string) []Target {
	if p == nil {
		return nil
	}
	if model == "" {
		model = p.DefaultModel
	}
	if targets, ok := p.Routes[model]; ok && len(targets) > 0 {
		return targets
	}
	return nil
}
