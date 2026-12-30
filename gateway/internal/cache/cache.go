package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/openai"
	"github.com/redis/go-redis/v9"
)

type Store struct {
	rdb *redis.Client
}

func New(rdb *redis.Client) *Store {
	return &Store{rdb: rdb}
}

type canonical struct {
	TenantID         string           `json:"tenant_id"`
	Model            string           `json:"model"`
	Messages         []openai.Message `json:"messages"`
	Temperature      *float64         `json:"temperature,omitempty"`
	TopP             *float64         `json:"top_p,omitempty"`
	MaxTokens        *int             `json:"max_tokens,omitempty"`
	Stop             json.RawMessage  `json:"stop,omitempty"`
	PresencePenalty  *float64         `json:"presence_penalty,omitempty"`
	FrequencyPenalty *float64         `json:"frequency_penalty,omitempty"`
}

func Key(tenantID string, req openai.ChatRequest) (string, error) {
	body, err := json.Marshal(canonical{
		TenantID:         tenantID,
		Model:            req.Model,
		Messages:         req.Messages,
		Temperature:      req.Temperature,
		TopP:             req.TopP,
		MaxTokens:        req.MaxTokens,
		Stop:             req.Stop,
		PresencePenalty:  req.PresencePenalty,
		FrequencyPenalty: req.FrequencyPenalty,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return "llmgw:cache:" + hex.EncodeToString(sum[:]), nil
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
		ttl = 5 * time.Minute
	}
	return s.rdb.Set(ctx, key, value, ttl).Err()
}

func EncodeResponse(resp openai.ChatResponse) ([]byte, error) {
	return json.Marshal(resp)
}

func DecodeResponse(raw []byte) (openai.ChatResponse, error) {
	var resp openai.ChatResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return openai.ChatResponse{}, fmt.Errorf("decode cached response: %w", err)
	}
	return resp, nil
}
