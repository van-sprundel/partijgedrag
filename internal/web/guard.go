package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const robotsTxt = `User-agent: *
Disallow: /api/
Disallow: /datakwaliteit
Disallow: /stemwijzer/resultaat/
Disallow: /coalitie/moties
Disallow: /partijgelijkenis/vergelijk?*category=
Disallow: /partijgelijkenis/vergelijk?*relation=
Disallow: /partijgelijkenis/vergelijk?*offset=
Disallow: /*limit=
Disallow: /*minCommon=
`

func serveRobots(response http.ResponseWriter, _ *http.Request) {
	response.Header().Set("Content-Type", "text/plain; charset=utf-8")
	response.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = response.Write([]byte(robotsTxt))
}

const RequestTimeout = 20 * time.Second

func Deadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		ctx, cancel := context.WithTimeout(request.Context(), RequestTimeout)
		defer cancel()
		next.ServeHTTP(response, request.WithContext(ctx))
	})
}

var heavySlots = make(chan struct{}, 2)

const heavyWait = 5 * time.Second

func Heavy(next http.HandlerFunc) http.HandlerFunc {
	return func(response http.ResponseWriter, request *http.Request) {
		wait, cancel := context.WithTimeout(request.Context(), heavyWait)
		defer cancel()
		select {
		case heavySlots <- struct{}{}:
			defer func() { <-heavySlots }()
			next(response, request)
		case <-wait.Done():
			WriteBusy(response)
		}
	}
}

func WriteBusy(response http.ResponseWriter) {
	Uncacheable(response)
	response.Header().Set("Retry-After", "30")
	http.Error(response, "Het is even druk. Probeer het zo opnieuw.", http.StatusServiceUnavailable)
}

func Uncacheable(response http.ResponseWriter) {
	header := response.Header()
	header.Del("ETag")
	header.Del("Last-Modified")
	header.Set("Cache-Control", "no-store")
}

func RequestGaveUp(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "57014" // query_canceled
}
