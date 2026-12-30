package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

type Config struct {
	Addr            string
	RedisAddr       string
	RedisPassword   string
	RedisDB         int
	LogLevel        string
	ShutdownTimeout time.Duration
	ProviderTimeout time.Duration
	CacheTTL        time.Duration
	PolicyChannel   string
	ProviderMode    string
	OpenAIAPIKey    string
	OpenAIBaseURL   string
	MockOpenAIURL   string
	MockBedrockURL  string
	AWSRegion       string
	BedrockEndpoint string
	RetryMax        int
	CircuitFailures int
	CircuitOpenFor  time.Duration
	DefaultCacheTTL time.Duration
}

func Load() (Config, error) {
	cfg := Config{
		Addr:            getenv("GATEWAY_ADDR", ":8080"),
		RedisAddr:       getenv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:   os.Getenv("REDIS_PASSWORD"),
		LogLevel:        getenv("LOG_LEVEL", "info"),
		ShutdownTimeout: durationEnv("SHUTDOWN_TIMEOUT", 15*time.Second),
		ProviderTimeout: durationEnv("PROVIDER_TIMEOUT", 30*time.Second),
		CacheTTL:        durationEnv("POLICY_CACHE_TTL", 30*time.Second),
		PolicyChannel:   getenv("POLICY_CHANNEL", "llmgw:policy-updates"),
		ProviderMode:    getenv("PROVIDER_MODE", "mock"),
		OpenAIAPIKey:    os.Getenv("OPENAI_API_KEY"),
		OpenAIBaseURL:   getenv("OPENAI_BASE_URL", "https://api.openai.com"),
		MockOpenAIURL:   getenv("MOCK_OPENAI_URL", "http://localhost:8081"),
		MockBedrockURL:  getenv("MOCK_BEDROCK_URL", "http://localhost:8081"),
		AWSRegion:       getenv("AWS_REGION", "us-east-1"),
		BedrockEndpoint: os.Getenv("BEDROCK_ENDPOINT"),
		RetryMax:        intEnv("RETRY_MAX", 2),
		CircuitFailures: intEnv("CIRCUIT_FAILURES", 5),
		CircuitOpenFor:  durationEnv("CIRCUIT_OPEN_FOR", 15*time.Second),
		DefaultCacheTTL: durationEnv("RESPONSE_CACHE_TTL", 5*time.Minute),
	}

	db, err := strconv.Atoi(getenv("REDIS_DB", "0"))
	if err != nil {
		return Config{}, fmt.Errorf("REDIS_DB: %w", err)
	}
	cfg.RedisDB = db
	return cfg, nil
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func durationEnv(key string, fallback time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}

func intEnv(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}
