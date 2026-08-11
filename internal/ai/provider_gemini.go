// internal/ai/provider_gemini.go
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

type GeminiProvider struct {
	httpClient *http.Client
	apiKey     string
	model      string
}

func NewGeminiProvider() *GeminiProvider {
	model := os.Getenv("GEMINI_MODEL")
	if model == "" {
		model = "gemini-3.6-flash"
	}
	return &GeminiProvider{
		httpClient: &http.Client{Timeout: 60 * time.Second},
		apiKey:     os.Getenv("GEMINI_API_KEY"),
		model:      model,
	}
}

func (p *GeminiProvider) Name() string {
	return "gemini"
}

func (p *GeminiProvider) IsConfigured() bool {
	return strings.TrimSpace(p.apiKey) != ""
}

func (p *GeminiProvider) StreamContent(ctx context.Context, req ProviderRequest, onChunk func(string)) (string, error) {
	if !p.IsConfigured() {
		return "", fmt.Errorf("GEMINI_API_KEY is not set")
	}

	modelsToTry := []string{p.model}
	if p.model != "gemini-3.6-flash" {
		modelsToTry = append(modelsToTry, "gemini-3.6-flash")
	}
	if p.model != "gemini-3.5-flash" {
		modelsToTry = append(modelsToTry, "gemini-3.5-flash")
	}

	var lastErr error
	for _, modelName := range modelsToTry {
		text, err := p.callModel(ctx, modelName, req, onChunk)
		if err == nil {
			return text, nil
		}
		lastErr = err
		if !strings.Contains(err.Error(), "429") && !strings.Contains(err.Error(), "404") {
			break
		}
	}

	return "", lastErr
}

func (p *GeminiProvider) callModel(ctx context.Context, modelName string, req ProviderRequest, onChunk func(string)) (string, error) {
	reqBody := geminiRequest{
		SystemInstruction: &geminiContent{
			Parts: []geminiPart{{Text: req.SystemPrompt}},
		},
		Contents: []geminiContent{
			{
				Role:  "user",
				Parts: []geminiPart{{Text: req.UserPrompt}},
			},
		},
		GenerationConfig: geminiGenConfig{
			Temperature:     0.8,
			MaxOutputTokens: 1024,
			TopP:            0.95,
		},
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("marshal gemini request: %w", err)
	}

	url := fmt.Sprintf(
		"https://generativelanguage.googleapis.com/v1beta/models/%s:streamGenerateContent?alt=sse&key=%s",
		modelName, p.apiKey,
	)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("build gemini request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("gemini request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		var jsonErr struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &jsonErr)

		if jsonErr.Error.Message != "" {
			return "", fmt.Errorf("Gemini API error (%d): %s", resp.StatusCode, jsonErr.Error.Message)
		}
		if resp.StatusCode == 429 {
			return "", fmt.Errorf("Gemini API rate limit / free tier quota exceeded (HTTP 429)")
		}
		if resp.StatusCode == 404 {
			return "", fmt.Errorf("Gemini model '%s' unavailable or API key invalid (HTTP 404)", modelName)
		}
		return "", fmt.Errorf("Gemini API error (%d)", resp.StatusCode)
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

		var chunk geminiStreamChunk
		if err := json.Unmarshal([]byte(jsonData), &chunk); err != nil {
			continue
		}

		if chunk.Error != nil {
			return fullText.String(), fmt.Errorf("gemini stream error: %s", chunk.Error.Message)
		}

		for _, candidate := range chunk.Candidates {
			for _, part := range candidate.Content.Parts {
				if part.Text != "" {
					fullText.WriteString(part.Text)
					onChunk(part.Text)
				}
			}
		}
	}

	return fullText.String(), scanner.Err()
}
