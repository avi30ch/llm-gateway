package router

import (
	"context"
	"fmt"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/circuit"
	"github.com/avi30ch/llm-gateway/gateway/internal/openai"
	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/avi30ch/llm-gateway/gateway/internal/providers"
	"github.com/avi30ch/llm-gateway/gateway/internal/retry"
)

type Outcome struct {
	Result   providers.Result
	Usage    openai.Usage
	Provider string
	Model    string
	Region   string
	Fallback bool
	Attempts int
}

type Router struct {
	providers map[string]providers.Provider
	breaker   *circuit.Registry
	retries   int
}

func New(providerMap map[string]providers.Provider, breaker *circuit.Registry, retries int) *Router {
	if retries < 1 {
		retries = 1
	}
	return &Router{providers: providerMap, breaker: breaker, retries: retries}
}

func (r *Router) Complete(ctx context.Context, route policy.Route, req openai.ChatRequest) (Outcome, error) {
	var last error
	attempts := 0
	for i, target := range route.Targets {
		p, ok := r.providers[target.Provider]
		if !ok {
			last = fmt.Errorf("unknown provider %q", target.Provider)
			continue
		}
		key := circuit.Key(target.Provider, target.Region)
		if !r.breaker.Allow(key) {
			last = fmt.Errorf("circuit open for %s", key)
			continue
		}

		var result providers.Result
		err := retry.Do(ctx, r.retries, 80*time.Millisecond, func() error {
			attempts++
			var callErr error
			result, callErr = p.Complete(ctx, providers.Call{Model: target.Model, Region: target.Region, Req: req})
			return callErr
		}, providers.IsRetryable)
		if err == nil {
			r.breaker.Success(key)
			return Outcome{
				Result:   result,
				Usage:    result.Response.Usage,
				Provider: target.Provider,
				Model:    target.Model,
				Region:   target.Region,
				Fallback: i > 0,
				Attempts: attempts,
			}, nil
		}
		r.breaker.Failure(key)
		last = err
	}
	if last == nil {
		last = fmt.Errorf("no providers configured for model %q", route.Alias)
	}
	return Outcome{Attempts: attempts}, last
}

func (r *Router) Stream(ctx context.Context, route policy.Route, req openai.ChatRequest, w providers.StreamWriter) (Outcome, error) {
	var last error
	attempts := 0
	started := false
	guard := &guardWriter{inner: w, started: &started}

	for i, target := range route.Targets {
		p, ok := r.providers[target.Provider]
		if !ok {
			last = fmt.Errorf("unknown provider %q", target.Provider)
			continue
		}
		key := circuit.Key(target.Provider, target.Region)
		if !r.breaker.Allow(key) {
			last = fmt.Errorf("circuit open for %s", key)
			continue
		}

		var usage openai.Usage
		err := retry.Do(ctx, r.retries, 80*time.Millisecond, func() error {
			if started {
				return fmt.Errorf("stream already started")
			}
			attempts++
			var callErr error
			usage, callErr = p.Stream(ctx, providers.Call{Model: target.Model, Region: target.Region, Req: req}, guard)
			return callErr
		}, func(err error) bool {
			return !started && providers.IsRetryable(err)
		})
		if err == nil {
			r.breaker.Success(key)
			return Outcome{
				Usage:    usage,
				Provider: target.Provider,
				Model:    target.Model,
				Region:   target.Region,
				Fallback: i > 0,
				Attempts: attempts,
			}, nil
		}
		r.breaker.Failure(key)
		last = err
		if started {
			return Outcome{Usage: usage, Provider: target.Provider, Model: target.Model, Region: target.Region, Fallback: i > 0, Attempts: attempts}, err
		}
	}
	if last == nil {
		last = fmt.Errorf("no providers configured for model %q", route.Alias)
	}
	return Outcome{Attempts: attempts}, last
}

type guardWriter struct {
	inner   providers.StreamWriter
	started *bool
}

func (g *guardWriter) WriteChunk(chunk openai.StreamChunk) error {
	*g.started = true
	return g.inner.WriteChunk(chunk)
}

func (g *guardWriter) WriteDone() error {
	*g.started = true
	return g.inner.WriteDone()
}
