package ingest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/categorize"
	"partijgedrag/internal/source/officielebekendmakingen"
	"partijgedrag/internal/source/openbesluitvorming"
	"partijgedrag/internal/source/tweedekamer"
)

type step struct {
	name     string
	optional bool
	run      func(context.Context) error
}

// runSteps stops at the first failing step, unless the step is optional and
// the sync itself was not cancelled.
func runSteps(ctx context.Context, steps []step) error {
	for _, s := range steps {
		fmt.Printf("sync step=%s\n", s.name)
		err := s.run(ctx)
		if err == nil {
			continue
		}
		if s.optional && ctx.Err() == nil {
			fmt.Printf("sync step=%s failed, continuing: %v\n", s.name, err)
			continue
		}
		return fmt.Errorf("%s: %w", s.name, err)
	}
	return nil
}

type changeWatch struct {
	pool        *pgxpool.Pool
	afterRunID  int64
	categorized bool
}

func watchChanges(ctx context.Context, pool *pgxpool.Pool) *changeWatch {
	watch := &changeWatch{pool: pool, afterRunID: -1}
	_ = pool.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM ingestion_runs`).Scan(&watch.afterRunID)
	return watch
}

func (watch *changeWatch) notify(ctx context.Context, onChanged func()) {
	if onChanged == nil {
		return
	}
	changed := watch.categorized
	if !changed {
		err := watch.pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM ingestion_runs WHERE id > $1 AND records_changed > 0)
		`, watch.afterRunID).Scan(&changed)
		if err != nil {
			changed = true
		}
	}
	if changed {
		onChanged()
	}
}

type TweedeKamerSync struct {
	Pool          *pgxpool.Pool
	Client        *tweedekamer.Client
	Documents     *officielebekendmakingen.Client
	InitialSince  time.Time
	CursorOverlap time.Duration
	OnDataChanged func()

	PartyMaxPages             int
	PartyBatchSize            int
	PartyLogoConcurrency      int
	MotionMaxPages            int
	MotionBatchSize           int
	MotionVoteLimit           int
	MotionVoteConcurrency     int
	MotionVoteResyncAfter     time.Duration
	MotionVoteResyncGrace     time.Duration
	MotionVoteUnsettledGrace  time.Duration
	MotionDocumentLimit       int
	MotionDocumentConcurrency int
	MotionDocumentResyncAfter time.Duration
	MotionDocumentResyncGrace time.Duration
	SkipParties               bool
	SkipMotions               bool
	SkipMotionVotes           bool
	SkipMotionDocuments       bool
	SkipCategorize            bool
}

func (sync TweedeKamerSync) Run(ctx context.Context) error {
	watch := watchChanges(ctx, sync.Pool)
	defer watch.notify(ctx, sync.OnDataChanged)
	if err := runSteps(ctx, sync.steps(watch)); err != nil {
		return err
	}
	fmt.Println("sync complete source=tweedekamer")
	return nil
}

func (sync TweedeKamerSync) steps(watch *changeWatch) []step {
	var steps []step
	if !sync.SkipParties {
		steps = append(steps, step{name: "parties", run: TweedeKamerPartyIngest{
			Pool:          sync.Pool,
			Client:        sync.Client,
			BatchSize:     sync.PartyBatchSize,
			MaxPages:      sync.PartyMaxPages,
			InitialSince:  sync.InitialSince,
			CursorOverlap: sync.CursorOverlap,
		}.Run})
		// Logos only decorate the party pages, so a failure must not hold up
		// the motions and votes the site depends on.
		steps = append(steps, step{name: "party-logos", optional: true, run: TweedeKamerPartyLogoIngest{
			Pool:        sync.Pool,
			Client:      sync.Client,
			BatchSize:   sync.PartyBatchSize,
			Concurrency: sync.PartyLogoConcurrency,
		}.Run})
	}
	if !sync.SkipMotions {
		steps = append(steps, step{name: "motions", run: TweedeKamerMotionIngest{
			Pool:          sync.Pool,
			Client:        sync.Client,
			BatchSize:     sync.MotionBatchSize,
			MaxPages:      sync.MotionMaxPages,
			InitialSince:  sync.InitialSince,
			CursorOverlap: sync.CursorOverlap,
		}.Run})
	}
	if !sync.SkipMotionVotes {
		steps = append(steps, step{name: "motion-votes", run: TweedeKamerMotionVotesIngest{
			Pool:           sync.Pool,
			Client:         sync.Client,
			Limit:          sync.MotionVoteLimit,
			Concurrency:    sync.MotionVoteConcurrency,
			ResyncAfter:    sync.MotionVoteResyncAfter,
			ResyncGrace:    sync.MotionVoteResyncGrace,
			UnsettledGrace: sync.MotionVoteUnsettledGrace,
		}.Run})
	}
	if !sync.SkipMotionDocuments {
		steps = append(steps, step{name: "motion-documents", run: TweedeKamerMotionDocumentsIngest{
			Pool:        sync.Pool,
			Client:      sync.Client,
			Documents:   sync.Documents,
			Limit:       sync.MotionDocumentLimit,
			Concurrency: sync.MotionDocumentConcurrency,
			ResyncAfter: sync.MotionDocumentResyncAfter,
			ResyncGrace: sync.MotionDocumentResyncGrace,
		}.Run})
	}
	if !sync.SkipCategorize {
		steps = append(steps, step{name: "categorize", run: func(ctx context.Context) error {
			stats, err := categorize.Run(ctx, sync.Pool, categorize.Options{})
			if err != nil {
				return err
			}
			fmt.Printf("categorize complete seen=%d matched=%d assignments=%d\n", stats.MotionsSeen, stats.MotionsMatched, stats.Assignments)
			watch.categorized = watch.categorized || stats.Assignments > 0
			return nil
		}})
	}
	return steps
}

const obvBlankRetryCooldown = 6 * time.Hour

type OpenBesluitvormingSync struct {
	Pool                *pgxpool.Pool
	Client              *openbesluitvorming.Client
	Sources             []string
	DocumentLimit       int
	DocumentResyncGrace time.Duration
	OnDataChanged       func()
}

// Run syncs each source in turn. A failing source is reported and skipped,
// so one broken council does not hold up the others.
func (sync OpenBesluitvormingSync) Run(ctx context.Context) error {
	watch := watchChanges(ctx, sync.Pool)
	defer watch.notify(ctx, sync.OnDataChanged)
	return syncEach(ctx, sync.Sources, func(source string) []step { return sync.steps(source, watch) })
}

func syncEach(ctx context.Context, sources []string, steps func(string) []step) error {
	var failures []error
	for _, source := range sources {
		source = strings.TrimSpace(source)
		if source == "" {
			continue
		}
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			break
		}
		if err := runSteps(ctx, steps(source)); err != nil {
			failures = append(failures, fmt.Errorf("%s %w", source, err))
		}
	}
	return errors.Join(failures...)
}

func (sync OpenBesluitvormingSync) steps(source string, watch *changeWatch) []step {
	steps := []step{{name: "motions", run: OpenBesluitvormingMotionIngest{
		Pool: sync.Pool, Client: sync.Client, Source: source, PageSize: 1000,
	}.Run}}
	if sync.DocumentLimit > 0 {
		steps = append(steps, step{name: "motion documents", run: OpenBesluitvormingMotionDocumentsIngest{
			Pool:          sync.Pool,
			Client:        sync.Client,
			Source:        source,
			Limit:         sync.DocumentLimit,
			ResyncGrace:   sync.DocumentResyncGrace,
			RetryCooldown: obvBlankRetryCooldown,
		}.Run})
	}
	return append(steps, step{name: "categorize", run: func(ctx context.Context) error {
		assigned, err := categorizeSource(ctx, sync.Pool, source)
		watch.categorized = watch.categorized || assigned
		return err
	}})
}

// categorizeSource assigns themes to a source's new motions. Gemeenten have
// no themes yet, which is not an error.
func categorizeSource(ctx context.Context, pool *pgxpool.Pool, source string) (bool, error) {
	jurisdiction, err := OpenBesluitvormingJurisdictionKey(ctx, pool, source)
	if err != nil {
		return false, err
	}
	stats, err := categorize.Run(ctx, pool, categorize.Options{Jurisdiction: jurisdiction})
	if errors.Is(err, categorize.ErrNoCategories) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	fmt.Printf("categorize complete jurisdiction=%s seen=%d matched=%d assignments=%d\n", jurisdiction, stats.MotionsSeen, stats.MotionsMatched, stats.Assignments)
	return stats.Assignments > 0, nil
}

// Every calls fn after first, then every interval after the previous call
// returned, until ctx is done.
func Every(ctx context.Context, first, interval time.Duration, fn func(context.Context)) {
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		fn(ctx)
		timer.Reset(interval)
	}
}
