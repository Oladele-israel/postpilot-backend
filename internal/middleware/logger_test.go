package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Oladele-israel/socialmedia-post-automation/internal/middleware"
)

type flusherRecorder struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (f *flusherRecorder) Flush() {
	f.flushed = true
	f.ResponseRecorder.Flush()
}

func TestRequestLogger_PreservesHttpFlusher(t *testing.T) {
	rec := &flusherRecorder{ResponseRecorder: httptest.NewRecorder()}

	handler := middleware.RequestLogger(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("expected response writer to implement http.Flusher")
		}
		flusher.Flush()
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/ai/generate", nil)
	handler.ServeHTTP(rec, req)

	if !rec.flushed {
		t.Errorf("expected Flush() to be called on underlying response writer")
	}
}
