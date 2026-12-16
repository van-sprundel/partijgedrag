package guard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"partijgedrag/internal/cache"
)

func TestHeavyAnswersBusyWhenFull(t *testing.T) {
	t.Parallel()
	guards := New(false)
	for range cap(guards.slots) {
		guards.slots <- struct{}{}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	request := httptest.NewRequest(http.MethodGet, "/coalitie", nil).WithContext(ctx)
	response := httptest.NewRecorder()
	response.Header().Set("ETag", `W/"x"`)
	response.Header().Set("Cache-Control", "public, max-age=300")

	guards.Heavy(func(http.ResponseWriter, *http.Request) { t.Fatal("handler ran without a slot") })(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", response.Code)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if response.Header().Get("ETag") != "" || response.Header().Get("Retry-After") == "" {
		t.Fatalf("headers = %v", response.Header())
	}
}

func TestDeadlineSetsRequestDeadline(t *testing.T) {
	t.Parallel()
	var deadline time.Time
	Deadline(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		deadline, _ = request.Context().Deadline()
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	if left := time.Until(deadline); left <= 0 || left > RequestTimeout {
		t.Fatalf("deadline in %s, want within %s", left, RequestTimeout)
	}
}

func TestDevResponsesAreNotCached(t *testing.T) {
	handler := New(true).Cached(cache.PolicyDynamic, func(http.ResponseWriter, *http.Request) {})
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := rec.Header().Get("Cache-Control"); got != "no-store, no-cache" {
		t.Fatalf("expected dev responses to be uncached, got %q", got)
	}
}
