// internal/ai/provider_anthropic.go
package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type AnthropicProvider struct {
	httpClient *http.Client
	apiKey     string
	model      string
}

func NewAnthropicProvider() *AnthropicProvider {
	model := os.Getenv("ANTHROPIC_MODEL")
	if model == "" {
		model = "claude-3-5-haiku-20241022"
	}
	return &AnthropicProvider{
		httpClient: &http.Client{Timeout: 60 * time.Second},
		apiKey:     os.Getenv("ANTHROPIC_API_KEY"),
		model:      model,
	}
}

func (p *AnthropicProvider) Name() string {
	return "anthropic"
}

func (p *AnthropicProvider) IsConfigured() bool {
	return strings.TrimSpace(p.apiKey) != ""
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type anthropicRequest struct {
	Model       string             `json:"model"`
	System      string             `json:"system"`
	Messages    []anthropicMessage `json:"messages"`
	MaxTokens   int                `json:"max_tokens"`
	Stream      bool               `json:"stream"`
	Temperature float64            `json:"temperature"`
}

type anthropicStreamChunk struct {
	Type  string `json:"type"`
	Delta struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"delta"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (p *AnthropicProvider) StreamContent(ctx context.Context, req ProviderRequest, onChunk func(string)) (string, error) {
	if !p.IsConfigured() {
		return "", fmt.Errorf("ANTHROPIC_API_KEY is not configured")
	}

	messages := []anthropicMessage{
		{Role: "user", Content: req.UserPrompt},
	}

	bodyObj := anthropicRequest{
		Model:       p.model,
		System:      req.SystemPrompt,
		Messages:    messages,
		MaxTokens:   1024,
		Stream:      true,
		Temperature: 0.7,
	}

	bodyBytes, err := json.Marshal(bodyObj)
	if err != nil {
		return "", fmt.Errorf("marshal anthropic request: %w", err)
	}

	endpoint := "https://api.anthropic.com/v1/messages"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("build anthropic request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", p.apiKey)
	httpReq.Header.Set("anthropic-version", "2023-06-01")

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("anthropic request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == 429 {
			return "", fmt.Errorf("Anthropic API rate limit (HTTP 429)")
		}
		return "", fmt.Errorf("Anthropic API error (%d): %s", resp.StatusCode, string(body))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 256*1024)

	var fullText strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		jsonData := strings.TrimPrefix(line, "data: ")

		var chunk anthropicStreamChunk
		if err := json.Unmarshal([]byte(jsonData), &chunk); err != nil {
			continue
		}

		if chunk.Error != nil {
			return fullText.String(), fmt.Errorf("anthropic stream error: %s", chunk.Error.Message)
		}

		if chunk.Type == "content_block_delta" && chunk.Delta.Text != "" {
			fullText.WriteString(chunk.Delta.Text)
			onChunk(chunk.Delta.Text)
		}
	}

	return fullText.String(), scanner.Err()
}
