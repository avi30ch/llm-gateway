package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/redis/go-redis/v9"
)

// Request is the subset of a chat completion that must match for a cache hit.
type Request struct {
	Model       string          `json:"model"`
	Messages    json.RawMessage `json:"messages"`
	Temperature *float64        `json:"temperature,omitempty"`
	MaxTokens   *int            `json:"max_tokens,omitempty"`
	TopP        *float64        `json:"top_p,omitempty"`
	Stop        json.RawMessage `json:"stop,omitempty"`
	Seed        *int            `json:"seed,omitempty"`
}

type Store struct {
	rdb *redis.Client
}

func New(rdb *redis.Client) *Store {
	return &Store{rdb: rdb}
}

func Key(tenantID string, req Request) (string, error) {
	normalized, err := Normalize(req)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(normalized)
	return "llm:cache:" + tenantID + ":" + hex.EncodeToString(sum[:]), nil
}

// Normalize produces a stable JSON encoding so equivalent requests share a key.
func Normalize(req Request) ([]byte, error) {
	var messages any
	if len(req.Messages) > 0 {
		if err := json.Unmarshal(req.Messages, &messages); err != nil {
			return nil, err
		}
	}
	var stop any
	if len(req.Stop) > 0 {
		if err := json.Unmarshal(req.Stop, &stop); err != nil {
			return nil, err
		}
	}

	payload := map[string]any{
		"model":    req.Model,
		"messages": canonicalize(messages),
		"stop":     canonicalize(stop),
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.MaxTokens != nil {
		payload["max_tokens"] = *req.MaxTokens
	}
	if req.TopP != nil {
		payload["top_p"] = *req.TopP
	}
	if req.Seed != nil {
		payload["seed"] = *req.Seed
	}
	return json.Marshal(payload)
}

func canonicalize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(t))
		for _, k := range keys {
			out[k] = canonicalize(t[k])
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = canonicalize(t[i])
		}
		return out
	default:
		return v
	}
}

func (s *Store) Get(ctx context.Context, key string) ([]byte, error) {
	raw, err := s.rdb.Get(ctx, key).Bytes()
	if err == redis.Nil {
		return nil, nil
	}
	return raw, err
}

func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		return nil
	}
	return s.rdb.Set(ctx, key, value, ttl).Err()
}
