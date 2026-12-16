package ingest

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Cursor struct {
	ApiUpdatedAt *time.Time `json:"apiUpdatedAt"`
}

func formatCursor(cursor Cursor) string {
	if cursor.ApiUpdatedAt == nil {
		return "null"
	}
	return cursor.ApiUpdatedAt.UTC().Format(time.RFC3339Nano)
}

type feedOptions struct {
	BatchSize     int
	MaxPages      int
	InitialSince  time.Time
	CursorOverlap time.Duration
	SinceOverride *time.Time
	ResetCursor   bool
}

// odataFeed pages through an OData collection filtered on ApiGewijzigdOp and
// advances the cursor only after a complete pass.
type odataFeed[R any] struct {
	pool      *pgxpool.Pool
	pipeline  string
	label     string
	options   feedOptions
	fetch     func(ctx context.Context, since time.Time, top, skip int, nextURL string) ([]R, string, error)
	store     func(ctx context.Context, jurisdictionKey string, record R) (bool, error)
	updatedAt func(R) *time.Time
}

func (feed odataFeed[R]) run(ctx context.Context) error {
	options := feed.options
	release, err := lockPipeline(ctx, feed.pool, tweedeKamerSourceKey, feed.pipeline)
	if err != nil {
		return err
	}
	defer release()

	source, err := tweedeKamerSource(ctx, feed.pool)
	if err != nil {
		return err
	}
	if options.ResetCursor {
		if err := resetCursor(ctx, feed.pool, tweedeKamerSourceKey, feed.pipeline); err != nil {
			return err
		}
	}

	initial := options.InitialSince
	cursorBefore := Cursor{ApiUpdatedAt: &initial}
	if _, err := loadCursor(ctx, feed.pool, tweedeKamerSourceKey, feed.pipeline, &cursorBefore); err != nil {
		return err
	}
	since := cursorSince(cursorBefore, options.InitialSince, options.CursorOverlap)
	if options.SinceOverride != nil {
		cursorBefore = Cursor{ApiUpdatedAt: options.SinceOverride}
		since = *options.SinceOverride
	}

	r, err := startRun(ctx, feed.pool, tweedeKamerSourceKey, feed.pipeline, cursorBefore)
	if err != nil {
		return err
	}

	seen, changed, pages, skip := 0, 0, 0, 0
	maxUpdatedAt := cursorBefore.ApiUpdatedAt
	nextURL := ""
	stopReason := ""
	for page := 1; ; page++ {
		records, next, err := feed.fetch(ctx, since, options.BatchSize, skip, nextURL)
		if err != nil {
			return r.fail(ctx, cursorBefore, seen, changed, err)
		}
		nextURL = next
		seen += len(records)
		skip += len(records)
		pages = page

		for _, record := range records {
			recordChanged, err := feed.store(ctx, source.JurisdictionKey, record)
			if err != nil {
				return r.fail(ctx, cursorBefore, seen, changed, err)
			}
			if recordChanged {
				changed++
			}
			if updated := feed.updatedAt(record); updated != nil && (maxUpdatedAt == nil || updated.After(*maxUpdatedAt)) {
				value := *updated
				maxUpdatedAt = &value
			}
		}

		hasMore := nextURL != "" || len(records) == options.BatchSize
		fmt.Printf("%spage=%d seen=%d changed=%d next=%t\n", feed.label, page, seen, changed, hasMore)
		if !hasMore {
			stopReason = "complete"
			break
		}
		if options.MaxPages > 0 && page >= options.MaxPages {
			stopReason = "max_pages"
			break
		}
	}

	cursorAfter := cursorBefore
	cursorSaved := stopReason == "complete"
	if cursorSaved {
		cursorAfter = Cursor{ApiUpdatedAt: maxUpdatedAt}
		if err := saveCursor(ctx, feed.pool, tweedeKamerSourceKey, feed.pipeline, cursorAfter); err != nil {
			return r.fail(ctx, cursorAfter, seen, changed, err)
		}
	}
	if err := r.succeed(ctx, cursorAfter, seen, changed, cursorSaved, stopReason); err != nil {
		return err
	}

	fmt.Printf(
		"%singestion complete run_id=%d pages=%d seen=%d changed=%d cursor_before=%s cursor_after=%s cursor_saved=%t stop_reason=%s\n",
		feed.label, r.ID, pages, seen, changed, formatCursor(cursorBefore), formatCursor(cursorAfter), cursorSaved, stopReason,
	)
	return nil
}

func cursorSince(cursor Cursor, initial time.Time, overlap time.Duration) time.Time {
	if cursor.ApiUpdatedAt == nil || cursor.ApiUpdatedAt.Equal(initial) {
		return initial
	}
	return cursor.ApiUpdatedAt.Add(-overlap)
}

type source struct {
	SourceKey       string
	JurisdictionKey string
	BaseURL         string
}

func tweedeKamerSource(ctx context.Context, pool *pgxpool.Pool) (source, error) {
	var result source
	err := pool.QueryRow(ctx, `
		SELECT source_key, jurisdiction_key, base_url
		FROM data_sources
		WHERE source_key = $1 AND enabled = true
	`, tweedeKamerSourceKey).Scan(&result.SourceKey, &result.JurisdictionKey, &result.BaseURL)
	if err != nil {
		return source{}, fmt.Errorf("get data source %s: %w", tweedeKamerSourceKey, err)
	}
	return result, nil
}
