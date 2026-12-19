// Package config loads the service settings from the environment.
package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the runtime configuration of the note-ai API.
type Config struct {
	Addr                    string
	DBPath                  string
	APIToken                string
	LLMBaseURL              string
	LLMAPIKey               string
	LLMModel                string
	LLMCheapModel           string
	LLMCheapReasoningEffort string
	LLMExtraHeaders         map[string]string
	// Embeddings drive RAG over notes. When unset they fall back to the LLM
	// endpoint, key and gateway headers.
	EmbeddingBaseURL      string
	EmbeddingAPIKey       string
	EmbeddingModel        string
	EmbeddingExtraHeaders map[string]string
	ContextNotes          int
	ContextChars          int
	RequestTimeout        time.Duration
	// HistoryMessages and HistoryChars cap the Ask AI dialog history sent to
	// the model. Older turns stay in SQLite but are not sent.
	HistoryMessages int
	HistoryChars    int
	// Registration controls POST /api/v1/auth/register: open, code or closed.
	Registration string
	// RegistrationCode is required when Registration is "code".
	RegistrationCode string
	// DefaultTimezone is used to resolve relative dates in plans.
	DefaultTimezone string
	// ObserverToken protects the internal monitoring API.
	ObserverToken string
	// VMBaseURL is the VictoriaMetrics base URL used by the monitoring API.
	VMBaseURL string
	// Prices per 1M tokens used to estimate model request costs (USD).
	LLMInputPricePer1M       float64
	LLMOutputPricePer1M      float64
	LLMCheapInputPricePer1M  float64
	LLMCheapOutputPricePer1M float64
	EmbeddingPricePer1M      float64
	UserRatePerMinute        int
	UserRatePerDay           int
	DailyBudgetUSD           float64
	QueueConcurrency         int
	QueueMaxWaiting          int
	QueueWaitTimeout         time.Duration
	LLMAttemptTimeout        time.Duration
	LLMMaxAttempts           int
}

// Load reads the configuration from environment variables and applies defaults
// that match a local Ollama instance.
func Load() Config {
	llmBase := trimSlash(env("LLM_BASE_URL", "http://127.0.0.1:11434/v1"))
	llmKey := os.Getenv("OPENAI_API_KEY")
	llmHeadersRaw := os.Getenv("LLM_EXTRA_HEADERS")
	embedBase := trimSlash(env("EMBEDDING_BASE_URL", llmBase))
	embedKey := os.Getenv("EMBEDDING_API_KEY")
	if embedKey == "" {
		embedKey = llmKey
	}
	embedHeadersRaw := os.Getenv("EMBEDDING_EXTRA_HEADERS")
	if embedHeadersRaw == "" {
		embedHeadersRaw = llmHeadersRaw
	}
	return Config{
		Addr:                     env("NOTEAI_ADDR", ":8080"),
		DBPath:                   env("NOTEAI_DB", "data/notes.db"),
		APIToken:                 os.Getenv("NOTEAI_API_TOKEN"),
		LLMBaseURL:               llmBase,
		LLMAPIKey:                llmKey,
		LLMModel:                 env("LLM_MODEL", "qwen2.5:7b"),
		LLMCheapModel:            env("LLM_CHEAP_MODEL", ""),
		LLMCheapReasoningEffort:  env("LLM_CHEAP_REASONING_EFFORT", "none"),
		LLMExtraHeaders:          ParseHeaders(llmHeadersRaw),
		EmbeddingBaseURL:         embedBase,
		EmbeddingAPIKey:          embedKey,
		EmbeddingModel:           env("EMBEDDING_MODEL", "bge-m3"),
		EmbeddingExtraHeaders:    ParseHeaders(embedHeadersRaw),
		ContextNotes:             envInt("NOTEAI_CONTEXT_NOTES", 5),
		ContextChars:             envInt("NOTEAI_CONTEXT_CHARS", 6000),
		RequestTimeout:           envDuration("NOTEAI_REQUEST_TIMEOUT", 120*time.Second),
		HistoryMessages:          envInt("NOTEAI_HISTORY_MESSAGES", 20),
		HistoryChars:             envInt("NOTEAI_HISTORY_CHARS", 12000),
		Registration:             normalizeRegistration(os.Getenv("NOTEAI_REGISTRATION")),
		RegistrationCode:         os.Getenv("NOTEAI_REGISTRATION_CODE"),
		DefaultTimezone:          env("NOTEAI_DEFAULT_TZ", "Europe/Moscow"),
		ObserverToken:            os.Getenv("NOTEAI_OBSERVER_TOKEN"),
		VMBaseURL:                trimSlash(env("VM_BASE_URL", "http://127.0.0.1:8428")),
		LLMInputPricePer1M:       envFloat("LLM_INPUT_PRICE_PER_1M", 0.12),
		LLMOutputPricePer1M:      envFloat("LLM_OUTPUT_PRICE_PER_1M", 0.48),
		LLMCheapInputPricePer1M:  envFloat("LLM_CHEAP_INPUT_PRICE_PER_1M", 0.07),
		LLMCheapOutputPricePer1M: envFloat("LLM_CHEAP_OUTPUT_PRICE_PER_1M", 0.281),
		EmbeddingPricePer1M:      envFloat("EMBEDDING_PRICE_PER_1M", 0.02),
		UserRatePerMinute:        envInt("NOTEAI_RATE_PER_MINUTE", 20),
		UserRatePerDay:           envInt("NOTEAI_RATE_PER_DAY", 500),
		DailyBudgetUSD:           envFloat("NOTEAI_DAILY_BUDGET_USD", 1.0),
		QueueConcurrency:         envInt("NOTEAI_QUEUE_CONCURRENCY", 4),
		QueueMaxWaiting:          envInt("NOTEAI_QUEUE_MAX_WAITING", 20),
		QueueWaitTimeout:         envDuration("NOTEAI_QUEUE_WAIT_TIMEOUT", 15*time.Second),
		LLMAttemptTimeout:        envDuration("LLM_ATTEMPT_TIMEOUT", 30*time.Second),
		LLMMaxAttempts:           envInt("LLM_MAX_ATTEMPTS", 3),
	}
}

func envFloat(key string, fallback float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(key)), 64)
	if err != nil || v < 0 {
		return fallback
	}
	return v
}

func normalizeRegistration(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "code":
		return "code"
	case "closed":
		return "closed"
	default:
		return "open"
	}
}

// ParseHeaders reads gateway headers from "Name: value; Name2: value2".
// Some OpenAI-compatible gateways require an extra routing header besides the
// bearer token; the value stays on the server, next to the key.
func ParseHeaders(raw string) map[string]string {
	headers := map[string]string{}
	for _, part := range strings.Split(raw, ";") {
		name, value, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if name == "" || value == "" {
			continue
		}
		headers[name] = value
	}
	return headers
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v, err := strconv.Atoi(os.Getenv(key))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v, err := time.ParseDuration(os.Getenv(key))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}
