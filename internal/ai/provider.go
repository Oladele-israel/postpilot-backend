// internal/ai/provider.go
package ai

import (
	"context"
)

// ─────────────────────────────────────────────────────────────────────────────
// MULTI-PROVIDER AI ARCHITECTURE
// ─────────────────────────────────────────────────────────────────────────────
// Abstract provider interface allowing seamless switching between LLM backends
// (Gemini, OpenAI / ChatGPT, Anthropic Claude, Groq, DeepSeek, Ollama, etc.)
// ─────────────────────────────────────────────────────────────────────────────

type ProviderRequest struct {
	Platform     string
	Tone         string
	SystemPrompt string
	UserPrompt   string
	Options      Options
}

type Provider interface {
	Name() string
	IsConfigured() bool
	StreamContent(ctx context.Context, req ProviderRequest, onChunk func(string)) (string, error)
}
