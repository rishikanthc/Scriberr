package llm

import (
	"context"
	"time"
)

// Per-provider defaults for the LLM HTTP request timeout. Local models
// (Ollama) can take many minutes to stream a long generation, while hosted
// API errors surface quickly, so they default to a shorter cap. A per-config
// override (TimeoutSeconds) applies to either provider.
var (
	defaultOpenAITimeout = 300 * time.Second
	defaultOllamaTimeout = 60 * time.Minute
)

// requestTimeout resolves an optional per-config override in seconds against
// a provider default. Non-positive or nil values keep the default.
func requestTimeout(defaultTimeout time.Duration, timeoutSeconds *int) time.Duration {
	if timeoutSeconds != nil && *timeoutSeconds > 0 {
		return time.Duration(*timeoutSeconds) * time.Second
	}
	return defaultTimeout
}

// Service is a provider-agnostic LLM interface
type Service interface {
	GetModels(ctx context.Context) ([]string, error)
	ChatCompletion(ctx context.Context, model string, messages []ChatMessage, temperature float64) (*ChatResponse, error)
	ChatCompletionStream(ctx context.Context, model string, messages []ChatMessage, temperature float64) (<-chan string, <-chan error)
	GetContextWindow(ctx context.Context, model string) (int, error)
}
