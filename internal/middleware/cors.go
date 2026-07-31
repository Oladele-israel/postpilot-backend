// internal/middleware/cors.go
package middleware

import (
	"net/http"
	"os"
)

// CORS handles cross-origin requests from the Next.js frontend.
// Must be the FIRST middleware registered — before auth, before routing.
func CORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Default to localhost, or use FRONTEND_URL
		allowedOrigin := os.Getenv("FRONTEND_URL")
		if allowedOrigin == "" {
			allowedOrigin = "http://localhost:3000"
		}

		// Ensure no trailing slash (browsers send Origin without trailing slash)
		if len(allowedOrigin) > 0 && allowedOrigin[len(allowedOrigin)-1] == '/' {
			allowedOrigin = allowedOrigin[:len(allowedOrigin)-1]
		}

		w.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		w.Header().Set("Access-Control-Max-Age", "86400") // cache preflight 24h

		// Browser sends OPTIONS before every cross-origin request
		// to check if the server allows it — we must respond 204 immediately
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}
