package router

import (
	"context"
	"fmt"
	"math/rand"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/circuit"
	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/avi30ch/llm-gateway/gateway/internal/provider"
)

type Result struct {
	Response *provider.ChatResponse
	Target   policy.Target
	Attempts int
	Fallback bool
}

type Router struct {
	registry  *provider.Registry
	breakers  *circuit.Group
	retryMax  int
	baseDelay time.Duration
	onError   func(providerName string)
	onCircuit func(target string, open bool)
}

func New(registry *provider.Registry, breakers *circuit.Group, retryMax int, baseDelay time.Duration) *Router {
	if retryMax < 0 {
		retryMax = 0
	}
	if baseDelay <= 0 {
		baseDelay = 50 * time.Millisecond
	}
	return &Router{
		registry:  registry,
		breakers:  breakers,
		retryMax:  retryMax,
		baseDelay: baseDelay,
	}
}

func (r *Router) OnError(fn func(string))         { r.onError = fn }
func (r *Router) OnCircuit(fn func(string, bool)) { r.onCircuit = fn }

func TargetKey(t policy.Target) string {
	return t.Provider + "/" + t.Region + "/" + t.Model
}

func (r *Router) Chat(ctx context.Context, targets []policy.Target, req provider.ChatRequest) (*Result, error) {
	return r.do(ctx, targets, req, nil)
}

func (r *Router) ChatStream(ctx context.Context, targets []policy.Target, req provider.ChatRequest, onDelta func(provider.StreamDelta) error) (*Result, error) {
	return r.do(ctx, targets, req, onDelta)
}

func (r *Router) do(ctx context.Context, targets []policy.Target, req provider.ChatRequest, onDelta func(provider.StreamDelta) error) (*Result, error) {
	if len(targets) == 0 {
		return nil, fmt.Errorf("no routes configured for model")
	}

	var lastErr error
	attempts := 0
	for i, target := range targets {
		key := TargetKey(target)
		if r.breakers != nil && !r.breakers.Allow(key) {
			lastErr = fmt.Errorf("circuit open for %s", key)
			if r.onCircuit != nil {
				r.onCircuit(key, true)
			}
			continue
		}
		if r.onCircuit != nil {
			r.onCircuit(key, r.breakers != nil && r.breakers.IsOpen(key))
		}

		client, err := r.registry.Get(target.Provider)
		if err != nil {
			lastErr = err
			continue
		}

		pt := provider.Target{Provider: target.Provider, Model: target.Model, Region: target.Region}
		for try := 0; try <= r.retryMax; try++ {
			attempts++
			var resp *provider.ChatResponse
			if onDelta != nil {
				resp, err = client.ChatStream(ctx, pt, req, onDelta)
			} else {
				resp, err = client.Chat(ctx, pt, req)
			}
			if err == nil {
				if r.breakers != nil {
					r.breakers.Success(key)
				}
				return &Result{Response: resp, Target: target, Attempts: attempts, Fallback: i > 0}, nil
			}
			lastErr = err
			if r.onError != nil {
				r.onError(target.Provider)
			}
			if !isRetryable(err) || try == r.retryMax {
				break
			}
			if sleepErr := sleepBackoff(ctx, r.baseDelay, try); sleepErr != nil {
				return nil, sleepErr
			}
		}
		if r.breakers != nil {
			r.breakers.Failure(key)
			if r.onCircuit != nil {
				r.onCircuit(key, r.breakers.IsOpen(key))
			}
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("all providers failed")
	}
	return nil, lastErr
}

func isRetryable(err error) bool {
	if err == nil {
		return false
	}
	if pe, ok := err.(*provider.Error); ok {
		return pe.Retryable
	}
	return true
}

func sleepBackoff(ctx context.Context, base time.Duration, attempt int) error {
	delay := base * time.Duration(1<<attempt)
	jitter := time.Duration(rand.Int63n(int64(base) + 1))
	timer := time.NewTimer(delay + jitter)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
