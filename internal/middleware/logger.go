// internal/middleware/logger.go
package middleware

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/Oladele-israel/socialmedia-post-automation/pkg/logger"
)

// responseWriterInterceptor wraps http.ResponseWriter to capture status code & bytes written.
type responseWriterInterceptor struct {
	http.ResponseWriter
	statusCode   int
	bytesWritten int
}

func (r *responseWriterInterceptor) WriteHeader(statusCode int) {
	r.statusCode = statusCode
	r.ResponseWriter.WriteHeader(statusCode)
}

func (r *responseWriterInterceptor) Write(b []byte) (int, error) {
	if r.statusCode == 0 {
		r.statusCode = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytesWritten += n
	return n, err
}

func (r *responseWriterInterceptor) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (r *responseWriterInterceptor) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// RequestLogger is an HTTP middleware that injects X-Request-ID and logs request latencies and status codes.
func RequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// Extract or generate Request ID
		reqID := r.Header.Get("X-Request-ID")
		if reqID == "" {
			reqID = uuid.New().String()
		}

		w.Header().Set("X-Request-ID", reqID)
		ctx := logger.ContextWithRequestID(r.Context(), reqID)
		r = r.WithContext(ctx)

		interceptor := &responseWriterInterceptor{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
		}

		next.ServeHTTP(interceptor, r)

		duration := time.Since(start)

		// Check if userID was injected by RequireAuth middleware downstream
		if userID := GetUserID(r); userID != "" {
			ctx = logger.ContextWithUserID(ctx, userID)
		}

		args := []any{
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", interceptor.statusCode),
			slog.Int("bytes", interceptor.bytesWritten),
			slog.Duration("duration_ms", duration),
			slog.String("remote_ip", r.RemoteAddr),
			slog.String("user_agent", r.UserAgent()),
		}

		switch {
		case interceptor.statusCode >= 500:
			logger.ErrorContext(ctx, "HTTP Server Error", args...)
		case interceptor.statusCode >= 400:
			logger.WarnContext(ctx, "HTTP Client Warning", args...)
		default:
			logger.InfoContext(ctx, "HTTP Request Completed", args...)
		}
	})
}
