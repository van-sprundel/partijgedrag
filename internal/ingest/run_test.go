package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/migrate"
)

func TestParallelCollectsEveryResult(t *testing.T) {
	t.Parallel()
	var got []int
	err := parallel(t.Context(), []int{1, 2, 3, 4, 5}, 3,
		func(_ context.Context, n int) int { return n * n },
		func(n int) error { got = append(got, n); return nil })
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []int{1, 4, 9, 16, 25}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestParallelStopsOnFirstError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	items := make([]int, 1000)
	processed := 0
	err := parallel(t.Context(), items, 2,
		func(ctx context.Context, n int) error { return nil },
		func(error) error { processed++; return boom })
	if !errors.Is(err, boom) || processed >= len(items) {
		t.Fatalf("err=%v processed=%d", err, processed)
	}
}

func TestParallelReportsCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := parallel(ctx, []int{1, 2}, 1, func(context.Context, int) int { return 0 }, func(int) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("partijgedrag_ingest_test_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err = pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if err = migrate.Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

type runRow struct {
	Status      string
	Seen        int
	CursorSaved bool
	StopReason  string
	Finished    bool
}

func lastRun(t *testing.T, pool *pgxpool.Pool, pipeline string) runRow {
	t.Helper()
	var row runRow
	err := pool.QueryRow(t.Context(), `
		SELECT status, records_seen, cursor_saved, COALESCE(stop_reason, ''), finished_at IS NOT NULL
		FROM ingestion_runs WHERE pipeline = $1 ORDER BY id DESC LIMIT 1
	`, pipeline).Scan(&row.Status, &row.Seen, &row.CursorSaved, &row.StopReason, &row.Finished)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestPipelineLockIsExclusive(t *testing.T) {
	pool := testPool(t)
	release, err := lockPipeline(t.Context(), pool, "s", "p")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockPipeline(t.Context(), pool, "s", "p"); err == nil {
		t.Fatal("second lock acquired while the first is held")
	}
	release()
	again, err := lockPipeline(t.Context(), pool, "s", "p")
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func TestCancelledRunIsClosed(t *testing.T) {
	pool := testPool(t)
	r, err := startRun(t.Context(), pool, tweedeKamerSourceKey, "test", Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = r.fail(ctx, Cursor{}, 3, 1, context.Canceled)
	if got := lastRun(t, pool, "test"); got.Status != "failed" || !got.Finished || got.Seen != 3 {
		t.Fatalf("run = %+v", got)
	}
}

type fakeRecord struct {
	id      int
	updated time.Time
}

func TestFeedAdvancesCursorOnlyAfterCompletePass(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	initial := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	day := func(d int) time.Time { return initial.AddDate(0, 0, d) }
	pages := [][]fakeRecord{{{1, day(3)}, {2, day(5)}}, {{3, day(4)}}}

	var sinces []time.Time
	stored := 0
	fetchErr := error(nil)
	feed := odataFeed[fakeRecord]{
		pool:     pool,
		pipeline: "test.raw",
		options:  feedOptions{BatchSize: 2, InitialSince: initial, CursorOverlap: time.Hour},
		fetch: func(_ context.Context, since time.Time, _, skip int, _ string) ([]fakeRecord, string, error) {
			if fetchErr != nil {
				return nil, "", fetchErr
			}
			sinces = append(sinces, since)
			return pages[min(skip/2, len(pages)-1)], "", nil
		},
		store:     func(context.Context, string, fakeRecord) (bool, error) { stored++; return true, nil },
		updatedAt: func(record fakeRecord) *time.Time { return &record.updated },
	}

	feed.options.MaxPages = 1
	if err := feed.run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := lastRun(t, pool, "test.raw"); got.StopReason != "max_pages" || got.CursorSaved {
		t.Fatalf("partial pass %+v", got)
	}

	feed.options.MaxPages = 0
	if err := feed.run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := lastRun(t, pool, "test.raw"); got.StopReason != "complete" || !got.CursorSaved || got.Seen != 3 {
		t.Fatalf("complete pass %+v", got)
	}

	sinces = nil
	if err := feed.run(ctx); err != nil {
		t.Fatal(err)
	}
	if want := day(5).Add(-time.Hour); !sinces[0].Equal(want) {
		t.Fatalf("next pass since %s, want %s with overlap", sinces[0], want)
	}

	fetchErr = errors.New("upstream down")
	if err := feed.run(ctx); !errors.Is(err, fetchErr) {
		t.Fatalf("err = %v", err)
	}
	if got := lastRun(t, pool, "test.raw"); got.Status != "failed" || got.StopReason != "error" {
		t.Fatalf("failed pass %+v", got)
	}
	var cursor Cursor
	if _, err := loadCursor(ctx, pool, tweedeKamerSourceKey, "test.raw", &cursor); err != nil || !cursor.ApiUpdatedAt.Equal(day(5)) {
		t.Fatalf("cursor %v, %v", formatCursor(cursor), err)
	}
}
