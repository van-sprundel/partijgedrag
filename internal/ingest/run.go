package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const finishTimeout = 10 * time.Second

func lockPipeline(ctx context.Context, pool *pgxpool.Pool, sourceKey, pipeline string) (func(), error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	lockKey := sourceKey + ":" + pipeline
	var acquired bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtext($1))", lockKey).Scan(&acquired); err != nil {
		conn.Release()
		return nil, err
	}
	if !acquired {
		conn.Release()
		return nil, fmt.Errorf("ingestion pipeline already running: %s/%s", sourceKey, pipeline)
	}
	return func() {
		_, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtext($1))", lockKey)
		conn.Release()
	}, nil
}

func loadCursor(ctx context.Context, pool *pgxpool.Pool, sourceKey, pipeline string, target any) (bool, error) {
	var raw []byte
	err := pool.QueryRow(ctx, `SELECT cursor FROM source_cursors WHERE source_key = $1 AND pipeline = $2`, sourceKey, pipeline).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, target)
}

func saveCursor(ctx context.Context, pool *pgxpool.Pool, sourceKey, pipeline string, cursor any) error {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO source_cursors (source_key, pipeline, cursor, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (source_key, pipeline)
		DO UPDATE SET cursor = EXCLUDED.cursor, updated_at = now()
	`, sourceKey, pipeline, string(raw))
	return err
}

func resetCursor(ctx context.Context, pool *pgxpool.Pool, sourceKey, pipeline string) error {
	_, err := pool.Exec(ctx, `DELETE FROM source_cursors WHERE source_key = $1 AND pipeline = $2`, sourceKey, pipeline)
	return err
}

// run is one ingestion_runs row, from "running" to "succeeded" or "failed".
type run struct {
	pool *pgxpool.Pool
	ID   int64
}

func startRun(ctx context.Context, pool *pgxpool.Pool, sourceKey, pipeline string, cursorBefore any) (run, error) {
	raw, err := json.Marshal(cursorBefore)
	if err != nil {
		return run{}, err
	}
	r := run{pool: pool}
	err = pool.QueryRow(ctx, `
		INSERT INTO ingestion_runs (source_key, pipeline, status, cursor_before)
		VALUES ($1, $2, 'running', $3)
		RETURNING id
	`, sourceKey, pipeline, string(raw)).Scan(&r.ID)
	return r, err
}

func (r run) succeed(ctx context.Context, cursorAfter any, seen, changed int, cursorSaved bool, stopReason string) error {
	return r.finish(ctx, "succeeded", cursorAfter, seen, changed, cursorSaved, stopReason, "")
}

// fail records err and returns it.
func (r run) fail(ctx context.Context, cursorAfter any, seen, changed int, err error) error {
	_ = r.finish(ctx, "failed", cursorAfter, seen, changed, false, "error", err.Error())
	return err
}

func (r run) finish(ctx context.Context, status string, cursorAfter any, seen, changed int, cursorSaved bool, stopReason, errorMessage string) error {
	raw, err := json.Marshal(cursorAfter)
	if err != nil {
		return err
	}
	// A cancelled sync must still close its run, or it stays "running".
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	_, err = r.pool.Exec(ctx, `
		UPDATE ingestion_runs
		SET status = $2, cursor_after = $3, records_seen = $4, records_changed = $5,
		    error_message = $6, cursor_saved = $7, stop_reason = $8, finished_at = now()
		WHERE id = $1
	`, r.ID, status, string(raw), seen, changed, nullIfEmpty(errorMessage), cursorSaved, stopReason)
	return err
}

const (
	defaultWorkers = 4
	maxWorkers     = 16
)

// parallel runs process over items on up to workers goroutines. collect sees
// every result on the calling goroutine; the first error it returns stops the
// remaining work and is returned.
func parallel[T, R any](ctx context.Context, items []T, workers int, process func(context.Context, T) R, collect func(R) error) error {
	if len(items) == 0 {
		return ctx.Err()
	}
	if workers <= 0 {
		workers = defaultWorkers
	}
	workers = min(workers, maxWorkers, len(items))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan T)
	results := make(chan R)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for item := range jobs {
				select {
				case results <- process(ctx, item):
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() {
		defer close(jobs)
		for _, item := range items {
			select {
			case jobs <- item:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(results)
	}()

	var firstErr error
	for result := range results {
		if err := collect(result); err != nil && firstErr == nil {
			firstErr = err
			cancel()
		}
	}
	if firstErr != nil {
		return firstErr
	}
	return context.Cause(ctx)
}
