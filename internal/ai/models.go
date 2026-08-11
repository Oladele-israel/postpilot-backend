// internal/ai/models.go
package ai

import (
	"encoding/json"
	"time"
)

// ── Request DTOs ─────────────────────────────────────────────────────────────

// GenerateInput is what the client sends to start AI content generation.
type GenerateInput struct {
	Prompt        string   `json:"prompt"         validate:"required,min=3,max=2000"`
	Platforms     []string `json:"platforms"      validate:"required,min=1"`
	Tone          string   `json:"tone"           validate:"required"`
	ContentType   string   `json:"content_type"`   // "written", "video_script", "brainstorm"
	Niche         string   `json:"niche"`          // e.g. "SaaS & Tech", "AI & Automation", "E-Commerce"
	Goal          string   `json:"goal"`           // "viral_views", "engagement_comments", "lead_conversions"
	SelectedAngle string   `json:"selected_angle"` // Optional angle picked from brainstorm
	Options       Options  `json:"options"`
}

// Options controls optional content additions.
type Options struct {
	IncludeHashtags bool   `json:"include_hashtags"`
	IncludeCTA      bool   `json:"include_cta"`
	IncludeEmoji    bool   `json:"include_emoji"`
	ContentType     string `json:"content_type,omitempty"`
	Niche           string `json:"niche,omitempty"`
	Goal            string `json:"goal,omitempty"`
	SelectedAngle   string `json:"selected_angle,omitempty"`
}

// ── Domain Model ─────────────────────────────────────────────────────────────

// Generation represents a saved AI generation in the database.
type Generation struct {
	ID        string          `db:"id"         json:"id"`
	UserID    string          `db:"user_id"    json:"user_id"`
	Prompt    string          `db:"prompt"     json:"prompt"`
	Platforms json.RawMessage `db:"platforms"  json:"platforms"`
	Tone      string          `db:"tone"       json:"tone"`
	Options   json.RawMessage `db:"options"    json:"options"`
	Results   json.RawMessage `db:"results"    json:"results"`
	CreatedAt time.Time       `db:"created_at" json:"created_at"`
}

// PlatformResult holds the generated content for a single platform.
type PlatformResult struct {
	Content     string `json:"content"`
	CharCount   int    `json:"char_count"`
	WithinLimit bool   `json:"within_limit"`
}

// ── Gemini API Types ─────────────────────────────────────────────────────────
// These mirror the Gemini REST API request/response shapes.
// We use raw HTTP instead of the SDK for transparency and fewer dependencies.

type geminiRequest struct {
	SystemInstruction *geminiContent   `json:"systemInstruction,omitempty"`
	Contents          []geminiContent  `json:"contents"`
	GenerationConfig  geminiGenConfig  `json:"generationConfig"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text string `json:"text"`
}

type geminiGenConfig struct {
	Temperature    float64 `json:"temperature"`
	MaxOutputTokens int    `json:"maxOutputTokens"`
	TopP           float64 `json:"topP"`
}

// geminiStreamChunk represents one SSE data line from Gemini's streaming API.
type geminiStreamChunk struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason,omitempty"`
	} `json:"candidates"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// ── Platform Character Limits ────────────────────────────────────────────────

var platformCharLimits = map[string]int{
	"linkedin":  3000,
	"x":         280,
	"instagram": 2200,
}
