// internal/ai/service.go
package ai

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
)

// ─────────────────────────────────────────────────────────────────────────────
// AI SERVICE — Multi-Provider Orchestrator
// ─────────────────────────────────────────────────────────────────────────────
// Manages LLM content generation across multiple AI providers:
//   - Google Gemini (gemini-1.5-flash, gemini-1.5-pro)
//   - OpenAI (gpt-4o, gpt-4o-mini, gpt-3.5-turbo)
//   - Anthropic (claude-3-5-sonnet, claude-3-5-haiku)
//   - Groq (llama-3.3-70b-versatile, etc.)
//   - DeepSeek (deepseek-chat)
//
// Automatically detects available API keys and seamlessly fails over if a
// provider experiences rate limits (HTTP 429).
// ─────────────────────────────────────────────────────────────────────────────

type Service struct {
	repo      *Repository
	providers []Provider
}

func NewService(repo *Repository) *Service {
	// Initialize all supported provider strategies
	allProviders := []Provider{
		NewNVIDIAProvider(),
		NewOpenAIProvider(),
		NewAnthropicProvider(),
		NewGeminiProvider(),
		NewGroqProvider(),
		NewDeepSeekProvider(),
	}

	// Filter down to configured providers
	var configured []Provider
	preferredProvider := strings.ToLower(strings.TrimSpace(os.Getenv("AI_PROVIDER")))

	// If explicit preferred provider is set (e.g. AI_PROVIDER=openai), move it to front
	if preferredProvider != "" && preferredProvider != "auto" {
		for _, p := range allProviders {
			if p.Name() == preferredProvider && p.IsConfigured() {
				configured = append(configured, p)
			}
		}
	}

	// Append remaining configured providers
	for _, p := range allProviders {
		if p.IsConfigured() {
			alreadyAdded := false
			for _, added := range configured {
				if added.Name() == p.Name() {
					alreadyAdded = true
					break
				}
			}
			if !alreadyAdded {
				configured = append(configured, p)
			}
		}
	}

	if len(configured) == 0 {
		log.Println("WARNING: No AI API keys detected in environment (GEMINI_API_KEY, OPENAI_API_KEY, ANTHROPIC_API_KEY, GROQ_API_KEY, DEEPSEEK_API_KEY). AI generation will return configuration error until an API key is added.")
	} else {
		providerNames := make([]string, len(configured))
		for i, p := range configured {
			providerNames[i] = p.Name()
		}
		log.Printf("🤖 AI Writer initialized with active providers: [%s]\n", strings.Join(providerNames, ", "))
	}

	return &Service{
		repo:      repo,
		providers: configured,
	}
}

// ── Platform-specific prompt rules ───────────────────────────────────────────

var platformRules = map[string]string{
	"linkedin": `You are writing a LinkedIn post.
Rules:
- Professional but engaging tone
- Optimal length: 800–1300 characters
- Use line breaks for readability (short paragraphs)
- Hard limit: 3000 characters
- The first line is the HOOK — make it compelling and curiosity-driving
- Do NOT use markdown formatting (no bold, italic, headers)
- Use plain text only, with line breaks for structure`,

	"x": `You are writing a post for X (formerly Twitter).
Rules:
- Punchy, concise, conversational language
- Hard limit: 280 characters — this is NON-NEGOTIABLE
- Every word must earn its place
- If the content absolutely requires more space, write a SINGLE tweet (not a thread)
- Use natural abbreviations where it helps
- Strong opening — users scroll fast`,

	"instagram": `You are writing an Instagram caption.
Rules:
- Visual storytelling tone — assume a compelling image/video accompanies this
- The first 125 characters are the "preview" — make them count
- Can extend up to 2200 characters
- Hashtags (if requested) go at the END, separated by two line breaks
- Maximum 15 relevant hashtags
- Use line breaks for readability`,
}

var toneInstructions = map[string]string{
	"professional":  "Write in a polished, authoritative voice. Sound like a respected industry leader.",
	"casual":        "Write in a friendly, conversational voice. Sound like a smart friend sharing insights.",
	"bold":          "Write with confidence and assertiveness. Make bold claims. Be direct and impactful.",
	"witty":         "Write with clever wordplay and humor. Be smart and entertaining, not corny.",
	"educational":   "Write in a clear, structured, teaching voice. Break down complex ideas simply.",
	"inspirational": "Write in a motivational, uplifting voice. Connect emotionally with the reader.",
}

// GenerateForPlatform streams AI-generated content for a single platform using active provider(s).
func (s *Service) GenerateForPlatform(
	ctx context.Context,
	prompt string,
	platform string,
	tone string,
	opts Options,
	onChunk func(text string),
) (string, error) {
	if len(s.providers) == 0 {
		return "", fmt.Errorf("no AI API key configured in environment. Please add an API key (OPENAI_API_KEY, ANTHROPIC_API_KEY, GEMINI_API_KEY, GROQ_API_KEY, or DEEPSEEK_API_KEY) to your backend .env file")
	}

	systemPrompt := s.buildSystemPrompt(platform, tone, opts)
	userPrompt := s.buildUserPrompt(prompt, platform)

	req := ProviderRequest{
		Platform:     platform,
		Tone:         tone,
		SystemPrompt: systemPrompt,
		UserPrompt:   userPrompt,
		Options:      opts,
	}

	var lastErr error
	for _, p := range s.providers {
		text, err := p.StreamContent(ctx, req, onChunk)
		if err == nil {
			return text, nil
		}
		lastErr = err
		log.Printf("provider [%s] generation attempt failed: %v. Trying next provider...", p.Name(), err)
	}

	return "", fmt.Errorf("all AI providers failed: %w", lastErr)
}

func (s *Service) buildSystemPrompt(platform, tone string, opts Options) string {
	var sb strings.Builder
	sb.WriteString("You are a World-Class AI Content Strategist, Viral Copywriter, and Executive Social Media Producer.\n")
	sb.WriteString("Your goal is to engineer content optimized for viral reach, high retention, comments, and conversions.\n\n")

	if opts.Niche != "" {
		sb.WriteString(fmt.Sprintf("Target Niche / Industry: %s\n", opts.Niche))
	}
	if opts.Goal != "" {
		sb.WriteString(fmt.Sprintf("Primary Virality Goal: %s\n\n", opts.Goal))
	}

	// ── 1. Video Script Mode ──────────────────────────────────────────────────
	if platform == "video_script" || opts.ContentType == "video_script" {
		sb.WriteString(`You are writing a 30-60 second Viral Short-Form Video Script (TikTok, Instagram Reels, YouTube Shorts).
Required Format Structure:
🎬 [0:00 - 0:03] HOOK (Visual Action + On-Screen Text + Spoken Audio) - Must interrupt scrollers within 0.5s.
💡 [0:03 - 0:15] THE PROBLEM / RETENTION BRIDGE - Agitate pain point or spike curiosity.
🔥 [0:15 - 0:45] THE SOLUTION / 3 VALUE POINTS - Deliver high-density, actionable value.
🚀 [0:45 - 0:60] HIGH-CONVERTING CTA - Clear direction to comment, save, or click bio link.

Format the output clearly with timestamps, [VISUAL CUES], [SPOKEN AUDIO], and [ON-SCREEN CAPTIONS].
Make the spoken audio natural, fast-paced, and punchy.`)
		return sb.String()
	}

	// ── 2. Viral Brainstorming Mode ───────────────────────────────────────────
	if platform == "brainstorm" || opts.ContentType == "brainstorm" {
		sb.WriteString(`You are conducting a Viral Content Brainstorming Session.
Analyze the user's topic and output EXACTLY 4 distinct high-performing post angles:

1. ⚡ CONTRARIAN HOT TAKE: Challenge popular advice or conventional wisdom in this niche.
2. 💡 STEP-BY-STEP TACTICAL GUIDE: A zero-to-one actionable framework tear-down.
3. 📖 STORY & TRANSFORMATION: A personal case study showing a major shift or lesson learned.
4. 📈 DATA-BACKED TREND: A surprising statistic, breakdown, or future prediction.

For each angle, provide:
- Angle Title
- Viral Hook Line (The first 1-2 sentences to test)
- Core Premise & Why it drives comments/shares`)
		return sb.String()
	}

	// ── 3. Platform Specific Written Posts ───────────────────────────────────
	if rules, ok := platformRules[platform]; ok {
		sb.WriteString(rules)
		sb.WriteString("\n\n")
	}

	if instruction, ok := toneInstructions[tone]; ok {
		sb.WriteString("Tone & Voice: ")
		sb.WriteString(instruction)
		sb.WriteString("\n\n")
	}

	if opts.SelectedAngle != "" {
		sb.WriteString(fmt.Sprintf("Specific Content Angle to Use: %s\n\n", opts.SelectedAngle))
	}

	sb.WriteString("Content Requirements:\n")
	if opts.IncludeHashtags {
		sb.WriteString("- Include relevant hashtags appropriate for this platform\n")
	} else {
		sb.WriteString("- Do NOT include hashtags\n")
	}
	if opts.IncludeCTA {
		sb.WriteString("- Include a clear, high-converting Call to Action (e.g. 'Drop a comment below with...', 'Save this for later', 'Link in bio')\n")
	}
	if opts.IncludeEmoji {
		sb.WriteString("- Use strategic emoji to highlight key takeaways and improve visual pacing\n")
	} else {
		sb.WriteString("- Minimal to no emoji; focus on clean visual typography\n")
	}

	sb.WriteString("\nIMPORTANT: Respond directly with the post copy ready for publication. Do NOT wrap in quotes or add meta commentary.")
	return sb.String()
}

func (s *Service) buildUserPrompt(prompt, platform string) string {
	if platform == "video_script" {
		return fmt.Sprintf("Create a viral short-form video script (30-60s) about the following topic:\n\n%s", prompt)
	}
	if platform == "brainstorm" {
		return fmt.Sprintf("Brainstorm 4 viral post angles for this topic:\n\n%s", prompt)
	}
	return fmt.Sprintf("Draft a viral %s post about the following topic:\n\n%s", platform, prompt)
}

func (s *Service) SaveGeneration(ctx context.Context, userID string, input GenerateInput, results map[string]PlatformResult) (*Generation, error) {
	return s.repo.SaveGeneration(ctx, userID, input, results)
}

func (s *Service) GetHistory(ctx context.Context, userID string, limit, offset int) ([]*Generation, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	return s.repo.GetHistory(ctx, userID, limit, offset)
}

func (s *Service) DeleteGeneration(ctx context.Context, id, userID string) error {
	return s.repo.DeleteGeneration(ctx, id, userID)
}
