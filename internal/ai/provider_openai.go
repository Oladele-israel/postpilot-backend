// internal/ai/provider_openai.go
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

// OpenAIProvider handles OpenAI (gpt-4o, gpt-4o-mini, gpt-3.5-turbo) as well as
// any OpenAI-compatible provider like Groq, DeepSeek, Together AI, OpenRouter, Ollama.
type OpenAIProvider struct {
	name       string
	httpClient *http.Client
	apiKey     string
	model      string
	baseURL    string
}

func NewOpenAIProvider() *OpenAIProvider {
	apiKey := os.Getenv("OPENAI_API_KEY")
	model := os.Getenv("OPENAI_MODEL")
	if model == "" {
		model = "gpt-4o-mini"
	}
	baseURL := os.Getenv("OPENAI_BASE_URL")
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}

	return &OpenAIProvider{
		name:       "openai",
		httpClient: &http.Client{Timeout: 60 * time.Second},
		apiKey:     apiKey,
		model:      model,
		baseURL:    strings.TrimSuffix(baseURL, "/"),
	}
}

func NewGroqProvider() *OpenAIProvider {
	apiKey := os.Getenv("GROQ_API_KEY")
	model := os.Getenv("GROQ_MODEL")
	if model == "" {
		model = "llama-3.3-70b-versatile"
	}
	return &OpenAIProvider{
		name:       "groq",
		httpClient: &http.Client{Timeout: 60 * time.Second},
		apiKey:     apiKey,
		model:      model,
		baseURL:    "https://api.groq.com/openai/v1",
	}
}

func NewDeepSeekProvider() *OpenAIProvider {
	apiKey := os.Getenv("DEEPSEEK_API_KEY")
	model := os.Getenv("DEEPSEEK_MODEL")
	if model == "" {
		model = "deepseek-chat"
	}
	return &OpenAIProvider{
		name:       "deepseek",
		httpClient: &http.Client{Timeout: 60 * time.Second},
		apiKey:     apiKey,
		model:      model,
		baseURL:    "https://api.deepseek.com/v1",
	}
}

func NewNVIDIAProvider() *OpenAIProvider {
	apiKey := os.Getenv("NVIDIA_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("NVCF_API_KEY")
	}
	model := os.Getenv("NVIDIA_MODEL")
	if model == "" {
		model = "meta/llama-3.3-70b-instruct"
	}
	return &OpenAIProvider{
		name:       "nvidia",
		httpClient: &http.Client{Timeout: 60 * time.Second},
		apiKey:     apiKey,
		model:      model,
		baseURL:    "https://integrate.api.nvidia.com/v1",
	}
}

func (p *OpenAIProvider) Name() string {
	return p.name
}

func (p *OpenAIProvider) IsConfigured() bool {
	return strings.TrimSpace(p.apiKey) != ""
}

type openAIChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIChatRequest struct {
	Model       string              `json:"model"`
	Messages    []openAIChatMessage `json:"messages"`
	Stream      bool                `json:"stream"`
	Temperature float64             `json:"temperature"`
}

type openAIStreamChunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (p *OpenAIProvider) StreamContent(ctx context.Context, req ProviderRequest, onChunk func(string)) (string, error) {
	if !p.IsConfigured() {
		return "", fmt.Errorf("%s API key is not configured", strings.ToUpper(p.name))
	}

	messages := []openAIChatMessage{
		{Role: "system", Content: req.SystemPrompt},
		{Role: "user", Content: req.UserPrompt},
	}

	bodyObj := openAIChatRequest{
		Model:       p.model,
		Messages:    messages,
		Stream:      true,
		Temperature: 0.7,
	}

	bodyBytes, err := json.Marshal(bodyObj)
	if err != nil {
		return "", fmt.Errorf("marshal %s request: %w", p.name, err)
	}

	endpoint := fmt.Sprintf("%s/chat/completions", p.baseURL)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("build %s request: %w", p.name, err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", fmt.Sprintf("Bearer %s", p.apiKey))

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("%s request failed: %w", p.name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == 429 {
			return "", fmt.Errorf("%s API rate limit (HTTP 429)", p.name)
		}
		return "", fmt.Errorf("%s API error (%d): %s", p.name, resp.StatusCode, string(body))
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
		if strings.TrimSpace(jsonData) == "[DONE]" {
			break
		}

		var chunk openAIStreamChunk
		if err := json.Unmarshal([]byte(jsonData), &chunk); err != nil {
			continue
		}

		if chunk.Error != nil {
			return fullText.String(), fmt.Errorf("%s stream error: %s", p.name, chunk.Error.Message)
		}

		for _, choice := range chunk.Choices {
			if choice.Delta.Content != "" {
				fullText.WriteString(choice.Delta.Content)
				onChunk(choice.Delta.Content)
			}
		}
	}

	return fullText.String(), scanner.Err()
}
