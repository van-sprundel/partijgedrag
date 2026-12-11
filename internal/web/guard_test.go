package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestRobotsTxt(t *testing.T) {
	server, err := New(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)

	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Disallow: /coalitie/moties") {
		t.Fatalf("robots.txt = %d %q", response.Code, response.Body.String())
	}
}

func TestHeavyAnswersBusyWhenFull(t *testing.T) {
	for range cap(heavySlots) {
		heavySlots <- struct{}{}
	}
	defer func() {
		for range cap(heavySlots) {
			<-heavySlots
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	request := httptest.NewRequest(http.MethodGet, "/coalitie", nil).WithContext(ctx)
	response := httptest.NewRecorder()
	response.Header().Set("ETag", `W/"x"`)
	response.Header().Set("Cache-Control", "public, max-age=300")

	Heavy(func(http.ResponseWriter, *http.Request) { t.Fatal("handler ran without a slot") })(response, request)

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
	var deadline time.Time
	Deadline(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		deadline, _ = request.Context().Deadline()
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	if left := time.Until(deadline); left <= 0 || left > RequestTimeout {
		t.Fatalf("deadline in %s, want within %s", left, RequestTimeout)
	}
}

func TestWriteErrorTreatsGivingUpAsBusy(t *testing.T) {
	for _, err := range []error{
		context.DeadlineExceeded,
		fmt.Errorf("load: %w", context.Canceled),
		&pgconn.PgError{Code: "57014"},
	} {
		response := httptest.NewRecorder()
		writeError(response, err)
		if response.Code != http.StatusServiceUnavailable {
			t.Errorf("writeError(%v) status = %d, want 503", err, response.Code)
		}
	}

	response := httptest.NewRecorder()
	response.Header().Set("Cache-Control", "public, max-age=300")
	writeError(response, fmt.Errorf("boom"))
	if response.Code != http.StatusInternalServerError || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("writeError(boom) = %d %q", response.Code, response.Header().Get("Cache-Control"))
	}
}
