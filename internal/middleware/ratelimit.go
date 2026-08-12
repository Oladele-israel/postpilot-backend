// internal/middleware/ratelimit.go
package middleware

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/Oladele-israel/socialmedia-post-automation/pkg/cache"
	"github.com/Oladele-israel/socialmedia-post-automation/pkg/logger"
)

// RateLimiter creates an HTTP middleware that enforces Redis sliding-window rate limits per user/IP.
func RateLimiter(redisClient *cache.RedisClient, limit int64, window time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Extract identifier (UserID if authenticated, otherwise Remote IP)
			identifier := GetUserID(r)
			if identifier == "" {
				identifier = r.RemoteAddr
			}

			// Resource namespace based on URL path
			resourceKey := fmt.Sprintf("%s:%s", r.URL.Path, identifier)

			allowed, remaining, resetSec, err := redisClient.RateLimit(r.Context(), resourceKey, limit, window)
			if err != nil {
				logger.ErrorContext(r.Context(), "Rate limiter redis check error", "error", err)
				// On redis error, fail open to avoid blocking legitimate users
				next.ServeHTTP(w, r)
				return
			}

			// Set standard rate limit headers
			w.Header().Set("X-RateLimit-Limit", fmt.Sprintf("%d", limit))
			w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%d", remaining))
			w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", resetSec))

			if !allowed {
				logger.WarnContext(r.Context(), "Rate limit exceeded", "identifier", identifier, "path", r.URL.Path)
				w.Header().Set("Retry-After", fmt.Sprintf("%d", resetSec))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)

				json.NewEncoder(w).Encode(map[string]interface{}{
					"error":               "rate limit exceeded — too many requests",
					"retry_after_seconds": resetSec,
				})
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
