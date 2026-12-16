package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"partijgedrag/internal/guard"
)

func TestRobotsTxt(t *testing.T) {
	server, err := New(nil, guard.New(false))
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
