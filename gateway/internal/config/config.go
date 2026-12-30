package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Addr             string
	RedisAddr        string
	RedisPassword    string
	RedisDB          int
	LogLevel         string
	ShutdownTimeout  time.Duration
	ProviderTimeout  time.Duration
	PolicyCacheTTL   time.Duration
	PolicyChannel    string
	ProviderMode     string
	OpenAIAPIKey     string
	OpenAIBaseURL    string
	MockOpenAIURL    string
	MockBedrockURL   string
	AWSRegion        string
	DefaultMaxTokens int
	RetryMax         int
	RetryBaseDelay   time.Duration
	CircuitFailures  int
	CircuitOpenFor   time.Duration
}

func Load() (Config, error) {
	cfg := Config{
		Addr:             getenv("GATEWAY_ADDR", ":8080"),
		RedisAddr:        getenv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:    os.Getenv("REDIS_PASSWORD"),
		LogLevel:         getenv("LOG_LEVEL", "info"),
		ShutdownTimeout:  durationEnv("SHUTDOWN_TIMEOUT", 15*time.Second),
		ProviderTimeout:  durationEnv("PROVIDER_TIMEOUT", 30*time.Second),
		PolicyCacheTTL:   durationEnv("POLICY_CACHE_TTL", 30*time.Second),
		PolicyChannel:    getenv("POLICY_CHANNEL", "llm:policy-updates"),
		ProviderMode:     strings.ToLower(getenv("PROVIDER_MODE", "mock")),
		OpenAIAPIKey:     os.Getenv("OPENAI_API_KEY"),
		OpenAIBaseURL:    strings.TrimRight(getenv("OPENAI_BASE_URL", "https://api.openai.com"), "/"),
		MockOpenAIURL:    strings.TrimRight(getenv("MOCK_OPENAI_URL", "http://localhost:8081"), "/"),
		MockBedrockURL:   strings.TrimRight(getenv("MOCK_BEDROCK_URL", "http://localhost:8081"), "/"),
		AWSRegion:        getenv("AWS_REGION", "us-east-1"),
		DefaultMaxTokens: intEnv("DEFAULT_MAX_TOKENS", 256),
		RetryMax:         intEnv("RETRY_MAX", 2),
		RetryBaseDelay:   durationEnv("RETRY_BASE_DELAY", 50*time.Millisecond),
		CircuitFailures:  intEnv("CIRCUIT_FAILURES", 5),
		CircuitOpenFor:   durationEnv("CIRCUIT_OPEN_FOR", 15*time.Second),
	}

	db, err := strconv.Atoi(getenv("REDIS_DB", "0"))
	if err != nil {
		return Config{}, fmt.Errorf("REDIS_DB: %w", err)
	}
	cfg.RedisDB = db

	switch cfg.ProviderMode {
	case "mock", "live", "auto":
	default:
		return Config{}, fmt.Errorf("PROVIDER_MODE must be mock, live, or auto")
	}
	return cfg, nil
}

func (c Config) UseMockProviders() bool {
	if c.ProviderMode == "mock" {
		return true
	}
	if c.ProviderMode == "live" {
		return false
	}
	// auto: stay on mocks unless a real credential is present
	return c.OpenAIAPIKey == "" && os.Getenv("AWS_ACCESS_KEY_ID") == ""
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
