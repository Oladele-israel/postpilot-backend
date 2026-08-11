// internal/ai/handler.go
package ai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/Oladele-israel/socialmedia-post-automation/internal/middleware"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/validator"
	"github.com/go-chi/chi/v5"
)

// ─────────────────────────────────────────────────────────────────────────────
// AI HANDLER
// ─────────────────────────────────────────────────────────────────────────────
// The generate endpoint uses Server-Sent Events (SSE) to stream AI-generated
// content in real-time. This creates a "typewriter effect" in the UI — text
// appears progressively instead of all at once after a long wait.
//
// SSE event protocol:
//
//   event: platform
//   data: {"platform": "linkedin"}
//
//   event: chunk
//   data: {"platform": "linkedin", "text": "Thrilled to "}
//
//   event: platform_done
//   data: {"platform": "linkedin", "char_count": 832, "within_limit": true}
//
//   event: error
//   data: {"platform": "linkedin", "message": "..."}
//
//   event: done
//   data: {"generation_id": "uuid", "platforms_generated": 2}
// ─────────────────────────────────────────────────────────────────────────────

type Handler struct {
	service *Service
}

func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

// Router registers all AI-related routes. All are protected by auth middleware.
func (h *Handler) Router(authMiddleware func(http.Handler) http.Handler) chi.Router {
	r := chi.NewRouter()
	r.Use(authMiddleware)

	r.Post("/generate", h.Generate)
	r.Get("/history", h.ListHistory)
	r.Delete("/history/{id}", h.DeleteHistory)

	return r
}

// Generate handles POST /api/ai/generate — the main SSE streaming endpoint.
func (h *Handler) Generate(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r)

	var input GenerateInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if errs := validator.Validate(input); errs != nil {
		respondValidation(w, errs)
		return
	}

	// ── Set SSE headers ──────────────────────────────────────────────────────
	// These headers tell the browser to treat this as an event stream,
	// not a regular JSON response. The connection stays open.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // disable nginx buffering if behind proxy

	flusher, ok := w.(http.Flusher)
	if !ok {
		respondError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	// ── Generate content for each platform sequentially ──────────────────────
	// Sequential (not parallel) so the SSE stream shows one platform at a time.
	// This gives a clear, focused UX: the user watches LinkedIn's draft complete,
	// then X's draft starts appearing.
	results := make(map[string]PlatformResult)

	for _, platform := range input.Platforms {
		// Signal: starting a new platform
		writeSSE(w, flusher, "platform", map[string]string{"platform": platform})

		// Stream chunks — each call to onChunk fires an SSE event
		fullText, err := h.service.GenerateForPlatform(
			r.Context(),
			input.Prompt,
			platform,
			input.Tone,
			input.Options,
			func(text string) {
				writeSSE(w, flusher, "chunk", map[string]string{
					"platform": platform,
					"text":     text,
				})
			},
		)

		if err != nil {
			writeSSE(w, flusher, "error", map[string]string{
				"platform": platform,
				"message":  err.Error(),
			})
			continue
		}

		// Calculate stats
		charCount := len([]rune(fullText))
		limit, hasLimit := platformCharLimits[platform]
		withinLimit := !hasLimit || charCount <= limit

		result := PlatformResult{
			Content:     fullText,
			CharCount:   charCount,
			WithinLimit: withinLimit,
		}
		results[platform] = result

		// Signal: platform generation complete
		writeSSE(w, flusher, "platform_done", map[string]interface{}{
			"platform":     platform,
			"char_count":   charCount,
			"within_limit": withinLimit,
		})
	}

	// ── Save to history ──────────────────────────────────────────────────────
	var generationID string
	if len(results) > 0 {
		gen, err := h.service.SaveGeneration(r.Context(), userID, input, results)
		if err != nil {
			fmt.Printf("warning: failed to save AI generation: %v\n", err)
		} else {
			generationID = gen.ID
		}
	}

	// Final event — signals the stream is complete
	writeSSE(w, flusher, "done", map[string]interface{}{
		"generation_id":       generationID,
		"platforms_generated": len(results),
	})
}

// ListHistory handles GET /api/ai/history — paginated generation history.
func (h *Handler) ListHistory(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r)

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))

	gens, err := h.service.GetHistory(r.Context(), userID, limit, offset)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to fetch history")
		return
	}

	respond(w, http.StatusOK, map[string]interface{}{
		"generations": gens,
		"total":       len(gens),
	})
}

// DeleteHistory handles DELETE /api/ai/history/{id}
func (h *Handler) DeleteHistory(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r)
	id := chi.URLParam(r, "id")

	if err := h.service.DeleteGeneration(r.Context(), id, userID); err != nil {
		respondError(w, http.StatusNotFound, "generation not found")
		return
	}

	respond(w, http.StatusOK, map[string]string{"message": "generation deleted"})
}

// ── SSE + JSON helpers ───────────────────────────────────────────────────────

// writeSSE writes a single Server-Sent Event and flushes immediately.
// Format: "event: <type>\ndata: <json>\n\n"
func writeSSE(w http.ResponseWriter, flusher http.Flusher, event string, data interface{}) {
	jsonBytes, err := json.Marshal(data)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(jsonBytes))
	flusher.Flush()
}

func respond(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func respondError(w http.ResponseWriter, status int, msg string) {
	respond(w, status, map[string]string{"error": msg})
}

func respondValidation(w http.ResponseWriter, errs interface{}) {
	respond(w, http.StatusUnprocessableEntity, map[string]interface{}{
		"error":  "validation failed",
		"fields": errs,
	})
}
