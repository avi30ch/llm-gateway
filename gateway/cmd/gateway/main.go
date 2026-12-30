package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/avi30ch/llm-gateway/gateway/internal/budget"
	"github.com/avi30ch/llm-gateway/gateway/internal/cache"
	"github.com/avi30ch/llm-gateway/gateway/internal/circuit"
	"github.com/avi30ch/llm-gateway/gateway/internal/config"
	"github.com/avi30ch/llm-gateway/gateway/internal/metrics"
	"github.com/avi30ch/llm-gateway/gateway/internal/policy"
	"github.com/avi30ch/llm-gateway/gateway/internal/providers"
	"github.com/avi30ch/llm-gateway/gateway/internal/router"
	"github.com/avi30ch/llm-gateway/gateway/internal/server"
	"github.com/avi30ch/llm-gateway/gateway/internal/usage"
	"github.com/redis/go-redis/v9"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("invalid config", "err", err)
		os.Exit(1)
	}

	log := newLogger(cfg.LogLevel)
	slog.SetDefault(log)

	rdb := redis.NewClient(&redis.Options{
		Addr:     cfg.RedisAddr,
		Password: cfg.RedisPassword,
		DB:       cfg.RedisDB,
	})
	defer func() { _ = rdb.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		cancel()
		log.Error("redis ping failed", "err", err, "addr", cfg.RedisAddr)
		os.Exit(1)
	}
	cancel()

	providerMap, err := buildProviders(cfg)
	if err != nil {
		log.Error("provider setup failed", "err", err)
		os.Exit(1)
	}

	store := policy.NewStore(rdb, cfg.CacheTTL)
	go policy.WatchUpdates(ctx, rdb, cfg.PolicyChannel, store, log)

	rt := router.New(providerMap, circuit.NewRegistry(cfg.CircuitFailures, cfg.CircuitOpenFor), cfg.RetryMax+1)
	srv := server.New(log, store, budget.New(rdb), cache.New(rdb), rt, usage.New(rdb), metrics.New(), rdb)
	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		log.Info("gateway listening", "addr", cfg.Addr, "provider_mode", cfg.ProviderMode)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server failed", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer shutdownCancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Error("graceful shutdown failed", "err", err)
		os.Exit(1)
	}
	log.Info("gateway stopped")
}

func buildProviders(cfg config.Config) (map[string]providers.Provider, error) {
	live := cfg.ProviderMode == "live"
	openaiBase := cfg.MockOpenAIURL
	openaiKey := ""
	bedrockMock := cfg.MockBedrockURL
	if live {
		openaiBase = cfg.OpenAIBaseURL
		openaiKey = cfg.OpenAIAPIKey
		bedrockMock = cfg.BedrockEndpoint
	}

	bedrock, err := providers.NewBedrock(bedrockMock, cfg.AWSRegion, cfg.ProviderTimeout, live && bedrockMock == "")
	if err != nil {
		return nil, err
	}
	return map[string]providers.Provider{
		"openai":  providers.NewOpenAI("openai", openaiBase, openaiKey, cfg.ProviderTimeout),
		"bedrock": bedrock,
	}, nil
}

func newLogger(level string) *slog.Logger {
	var lv slog.Level
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lv}))
}
