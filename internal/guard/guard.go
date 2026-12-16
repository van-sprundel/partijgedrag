package guard

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"partijgedrag/internal/cache"
)

const (
	RequestTimeout = 20 * time.Second
	heavySlots     = 2
	heavyWait      = 5 * time.Second
)

type Guards struct {
	Dev   bool
	slots chan struct{}
}

func New(dev bool) *Guards {
	return &Guards{Dev: dev, slots: make(chan struct{}, heavySlots)}
}

func (guards *Guards) Heavy(next http.HandlerFunc) http.HandlerFunc {
	return func(response http.ResponseWriter, request *http.Request) {
		wait, cancel := context.WithTimeout(request.Context(), heavyWait)
		defer cancel()
		select {
		case guards.slots <- struct{}{}:
			defer func() { <-guards.slots }()
			next(response, request)
		case <-wait.Done():
			WriteBusy(response)
		}
	}
}

func (guards *Guards) Cached(policy cache.CachePolicy, next http.HandlerFunc) http.HandlerFunc {
	if guards.Dev {
		policy = cache.PolicyNoStore
	}
	return cache.Global().Middleware(policy, next)
}

func Deadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		ctx, cancel := context.WithTimeout(request.Context(), RequestTimeout)
		defer cancel()
		next.ServeHTTP(response, request.WithContext(ctx))
	})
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
