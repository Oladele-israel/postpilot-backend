// internal/middleware/idempotency.go
package middleware

import (
	"bytes"
	"encoding/json"
	"net/http"
	"time"

	"github.com/Oladele-israel/socialmedia-post-automation/pkg/cache"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/logger"
)

type CachedResponse struct {
	StatusCode int                 `json:"status_code"`
	Headers    map[string][]string `json:"headers"`
	Body       string              `json:"body"`
}

type responseRecorder struct {
	http.ResponseWriter
	statusCode int
	body       *bytes.Buffer
}

func (r *responseRecorder) WriteHeader(statusCode int) {
	r.statusCode = statusCode
	r.ResponseWriter.WriteHeader(statusCode)
}

func (r *responseRecorder) Write(b []byte) (int, error) {
	if r.statusCode == 0 {
		r.statusCode = http.StatusOK
	}
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}

func (r *responseRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (r *responseRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// Idempotency middleware enforces idempotent execution for mutating requests (POST, PUT, PATCH, DELETE).
// If a request includes an `Idempotency-Key` header, subsequent identical requests will return the cached response immediately.
func Idempotency(redisClient *cache.RedisClient) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Only apply to mutating HTTP methods
			if r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch && r.Method != http.MethodDelete {
				next.ServeHTTP(w, r)
				return
			}

			// Streaming / SSE endpoints should not be buffered for idempotency replay
			if r.Header.Get("Accept") == "text/event-stream" || r.URL.Path == "/api/ai/generate" {
				next.ServeHTTP(w, r)
				return
			}

			idempotencyKey := r.Header.Get("Idempotency-Key")
			if idempotencyKey == "" {
				next.ServeHTTP(w, r)
				return
			}

			// User namespace to isolate keys per user
			userID := GetUserID(r)
			redisKey := userID + ":" + idempotencyKey

			// Check Redis for previous cached response
			recordStr, err := redisClient.GetIdempotencyRecord(r.Context(), redisKey)
			if err != nil {
				logger.ErrorContext(r.Context(), "Idempotency redis read error", "error", err)
			}

			if recordStr != "" {
				if recordStr == "IN_PROGRESS" {
					logger.WarnContext(r.Context(), "Concurrent idempotent request rejected", "key", idempotencyKey)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusConflict)
					json.NewEncoder(w).Encode(map[string]string{
						"error": "a request with this Idempotency-Key is currently being processed",
					})
					return
				}

				// Cached Response Found! Replay exact HTTP headers & payload
				var cached CachedResponse
				if err := json.Unmarshal([]byte(recordStr), &cached); err == nil {
					logger.InfoContext(r.Context(), "Replaying cached idempotent response", "key", idempotencyKey)

					for hKey, hVals := range cached.Headers {
						for _, hVal := range hVals {
							w.Header().Add(hKey, hVal)
						}
					}
					w.Header().Set("X-Cache", "HIT-IDEMPOTENT")
					w.WriteHeader(cached.StatusCode)
					w.Write([]byte(cached.Body))
					return
				}
			}

			// Lock in progress for 60 seconds to prevent concurrent duplicate execution
			if err := redisClient.SetIdempotencyRecord(r.Context(), redisKey, "IN_PROGRESS", 60*time.Second); err != nil {
				logger.ErrorContext(r.Context(), "Failed to set idempotency lock in Redis", "error", err)
			}

			// Wrap response writer to capture HTTP output
			buf := &bytes.Buffer{}
			recorder := &responseRecorder{
				ResponseWriter: w,
				statusCode:     http.StatusOK,
				body:           buf,
			}

			next.ServeHTTP(recorder, r)

			// Store response in Redis with a 24-hour TTL for replay
			cachedData := CachedResponse{
				StatusCode: recorder.statusCode,
				Headers:    recorder.Header(),
				Body:       buf.String(),
			}

			if serialized, err := json.Marshal(cachedData); err == nil {
				if err := redisClient.SetIdempotencyRecord(r.Context(), redisKey, string(serialized), 24*time.Hour); err != nil {
					logger.ErrorContext(r.Context(), "Failed to save idempotency response to Redis", "error", err)
				}
			}
		})
	}
}
