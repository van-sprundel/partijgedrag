package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"partijgedrag/internal/cache"
	"partijgedrag/internal/categorize"
	"partijgedrag/internal/config"
	"partijgedrag/internal/db"
	"partijgedrag/internal/httpapi"
	"partijgedrag/internal/ingest"
	"partijgedrag/internal/inspect"
	"partijgedrag/internal/migrate"
	"partijgedrag/internal/source/officielebekendmakingen"
	"partijgedrag/internal/source/tweedekamer"
	"partijgedrag/internal/status"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer database.Close()

	args := os.Args[1:]
	if len(args) == 0 {
		return usage()
	}

	switch args[0] {
	case "migrate":
		return migrate.Run(ctx, database.Pool)
	case "ingest":
		return runIngest(ctx, cfg, database, args[1:])
	case "sync":
		return runSync(ctx, cfg, database, args[1:])
	case "status":
		return runStatus(ctx, database, args[1:])
	case "maintenance":
		return runMaintenance(ctx, database, args[1:])
	case "inspect":
		return runInspect(ctx, database, args[1:])
	case "serve":
		if err := migrate.Run(ctx, database.Pool); err != nil {
			return fmt.Errorf("migrate on startup: %w", err)
		}
		if err := cache.Global().Refresh(ctx, database.Pool); err != nil {
			fmt.Fprintf(os.Stderr, "initial cache refresh: %v\n", err)
		}
		go cache.Global().Watch(ctx, database.Pool)

		if cfg.SyncInterval > 0 {
			fmt.Printf("built-in sync scheduler enabled interval=%s (set SYNC_INTERVAL=0 to disable)\n", cfg.SyncInterval)
			go runPeriodicSync(ctx, cfg, database)
		}

		if cfg.Dev {
			fmt.Println("dev mode enabled: templates and static files reload from disk")
		}

		address := fmt.Sprintf("%s:%d", cfg.HTTPHost, cfg.HTTPPort)
		fmt.Printf("partijgedrag listening on http://%s\n", address)
		server := httpapi.Server{Pool: database.Pool, Dev: cfg.Dev}
		err := httpapi.ListenAndServe(ctx, address, server.Handler())
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	default:
		return usage()
	}
}

func runMaintenance(ctx context.Context, database *db.DB, args []string) error {
	if len(args) == 0 {
		return usage()
	}

	switch args[0] {
	case "fail-stale-runs":
		return runMaintenanceFailStaleRuns(ctx, database, args[1:])
	case "categorize":
		return runMaintenanceCategorize(ctx, database, args[1:])
	default:
		return usage()
	}
}

func runMaintenanceCategorize(ctx context.Context, database *db.DB, args []string) error {
	flags := flag.NewFlagSet("maintenance categorize", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	batchSize := flags.Int("batch-size", 500, "motions to categorize per batch")
	maxMotions := flags.Int("max-motions", 0, "maximum motions to categorize, 0 means all")
	recategorize := flags.Bool("recategorize", false, "clear existing assignments and evaluate all motions again")
	jurisdiction := flags.String("jurisdiction", "nl-tweede-kamer", "jurisdiction key, e.g. nl-provincie-limburg")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usage()
	}
	if *batchSize <= 0 {
		return fmt.Errorf("--batch-size must be greater than 0")
	}
	if *maxMotions < 0 {
		return fmt.Errorf("--max-motions must be 0 or greater")
	}

	stats, err := categorize.Run(ctx, database.Pool, categorize.Options{
		Jurisdiction: *jurisdiction,
		BatchSize:    *batchSize,
		MaxMotions:   *maxMotions,
		Recategorize: *recategorize,
	})
	if err != nil {
		return err
	}
	fmt.Printf("categorize complete seen=%d matched=%d assignments=%d\n", stats.MotionsSeen, stats.MotionsMatched, stats.Assignments)
	return nil
}

func runMaintenanceFailStaleRuns(ctx context.Context, database *db.DB, args []string) error {
	flags := flag.NewFlagSet("maintenance fail-stale-runs", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	olderThan := flags.Duration("older-than", time.Hour, "mark running ingestion runs older than this duration as failed")
	limit := flags.Int("limit", 50, "maximum stale runs to show in dry-run mode")
	apply := flags.Bool("apply", false, "write changes; without this flag the command is a dry run")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usage()
	}
	if *olderThan <= 0 {
		return fmt.Errorf("--older-than must be greater than 0")
	}
	if *limit <= 0 {
		return fmt.Errorf("--limit must be greater than 0")
	}

	var runs []status.StaleRunningRun
	var err error
	if *apply {
		runs, err = status.FailStaleRunningRuns(ctx, database.Pool, *olderThan)
	} else {
		runs, err = status.LoadStaleRunningRuns(ctx, database.Pool, *olderThan, *limit)
	}
	if err != nil {
		return err
	}

	action := "would_mark_failed"
	if *apply {
		action = "marked_failed"
	}
	fmt.Printf("%s=%d older_than=%s\n", action, len(runs), olderThan.String())
	for _, run := range runs {
		fmt.Printf("#%d %s/%s started=%s\n", run.ID, run.SourceKey, run.Pipeline, run.StartedAt.Format(time.RFC3339))
	}
	if !*apply && len(runs) > 0 {
		fmt.Println("dry_run=true rerun_with=--apply")
	}
	return nil
}

func runInspect(ctx context.Context, database *db.DB, args []string) error {
	if len(args) != 2 || args[0] != "motion" {
		return usage()
	}
	return inspect.PrintMotion(ctx, database.Pool, os.Stdout, args[1])
}

func runIngest(ctx context.Context, cfg config.Config, database *db.DB, args []string) error {
	if len(args) >= 2 && args[0] == "openbesluitvorming" {
		return runIngestOpenBesluitvorming(ctx, cfg, database, args[1:])
	}
	if len(args) < 2 || args[0] != "tweedekamer" {
		return usage()
	}

	switch args[1] {
	case "parties":
		return runIngestParties(ctx, cfg, database, args[2:])
	case "party-logos":
		return runIngestPartyLogos(ctx, cfg, database, args[2:])
	case "motions":
		return runIngestMotions(ctx, cfg, database, args[2:])
	case "motion-votes":
		return runIngestMotionVotes(ctx, cfg, database, args[2:])
	case "motion-documents":
		return runIngestMotionDocuments(ctx, cfg, database, args[2:])
	default:
		return usage()
	}
}

func runIngestParties(ctx context.Context, cfg config.Config, database *db.DB, args []string) error {
	flags := flag.NewFlagSet("ingest tweedekamer parties", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	maxPages := flags.Int("max-pages", cfg.TweedeKamerMaxPages, "maximum OData pages to process, 0 means all")
	batchSize := flags.Int("batch-size", cfg.TweedeKamerBatchSize, "records per OData page")
	resetCursor := flags.Bool("reset-cursor", false, "delete the stored cursor before ingesting")
	sinceValue := flags.String("since", "", "override cursor with an RFC3339 ApiGewijzigdOp timestamp")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *batchSize <= 0 {
		return fmt.Errorf("--batch-size must be greater than 0")
	}
	if *maxPages < 0 {
		return fmt.Errorf("--max-pages must be 0 or greater")
	}

	var sinceOverride *time.Time
	if *sinceValue != "" {
		parsed, err := time.Parse(time.RFC3339, *sinceValue)
		if err != nil {
			return fmt.Errorf("parse --since: %w", err)
		}
		sinceOverride = &parsed
	}

	job := ingest.TweedeKamerPartyIngest{
		Pool:          database.Pool,
		Client:        tweedekamer.NewClient(cfg.TweedeKamerODataBaseURL),
		BatchSize:     *batchSize,
		MaxPages:      *maxPages,
		InitialSince:  cfg.TweedeKamerInitialSince,
		CursorOverlap: cfg.CursorOverlap,
		SinceOverride: sinceOverride,
		ResetCursor:   *resetCursor,
	}
	return job.Run(ctx)
}

func runIngestPartyLogos(ctx context.Context, cfg config.Config, database *db.DB, args []string) error {
	flags := flag.NewFlagSet("ingest tweedekamer party-logos", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	batchSize := flags.Int("batch-size", cfg.TweedeKamerBatchSize, "records per OData page while listing parties")
	concurrency := flags.Int("concurrency", 4, "number of logos to download in parallel")
	resyncAfter := flags.Duration("resync-after", 0, "also refetch logos synced before this duration, e.g. 720h; 0 means only missing")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *batchSize <= 0 {
		return fmt.Errorf("--batch-size must be greater than 0")
	}
	if *concurrency <= 0 {
		return fmt.Errorf("--concurrency must be greater than 0")
	}
	if *resyncAfter < 0 {
		return fmt.Errorf("--resync-after must be 0 or greater")
	}

	job := ingest.TweedeKamerPartyLogoIngest{
		Pool:        database.Pool,
		Client:      tweedekamer.NewClient(cfg.TweedeKamerODataBaseURL),
		BatchSize:   *batchSize,
		Concurrency: *concurrency,
		ResyncAfter: *resyncAfter,
	}
	return job.Run(ctx)
}

func runIngestMotions(ctx context.Context, cfg config.Config, database *db.DB, args []string) error {
	flags := flag.NewFlagSet("ingest tweedekamer motions", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	maxPages := flags.Int("max-pages", cfg.TweedeKamerMaxPages, "maximum OData pages to process, 0 means all")
	batchSize := flags.Int("batch-size", cfg.TweedeKamerBatchSize, "records per OData page")
	resetCursor := flags.Bool("reset-cursor", false, "delete the stored cursor before ingesting")
	sinceValue := flags.String("since", "", "override cursor with an RFC3339 ApiGewijzigdOp timestamp")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *batchSize <= 0 {
		return fmt.Errorf("--batch-size must be greater than 0")
	}
	if *maxPages < 0 {
		return fmt.Errorf("--max-pages must be 0 or greater")
	}

	var sinceOverride *time.Time
	if *sinceValue != "" {
		parsed, err := time.Parse(time.RFC3339, *sinceValue)
		if err != nil {
			return fmt.Errorf("parse --since: %w", err)
		}
		sinceOverride = &parsed
	}

	job := ingest.TweedeKamerMotionIngest{
		Pool:          database.Pool,
		Client:        tweedekamer.NewClient(cfg.TweedeKamerODataBaseURL),
		BatchSize:     *batchSize,
		MaxPages:      *maxPages,
		InitialSince:  cfg.TweedeKamerInitialSince,
		CursorOverlap: cfg.CursorOverlap,
		SinceOverride: sinceOverride,
		ResetCursor:   *resetCursor,
	}
	return job.Run(ctx)
}

func runIngestMotionVotes(ctx context.Context, cfg config.Config, database *db.DB, args []string) error {
	flags := flag.NewFlagSet("ingest tweedekamer motion-votes", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	limit := flags.Int("limit", 25, "number of motions to sync votes for")
	concurrency := flags.Int("concurrency", 4, "number of motions to sync in parallel")
	resyncAfter := flags.Duration("resync-after", 0, "also resync motions whose votes were synced before this duration, e.g. 168h; 0 means only unsynced")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *limit <= 0 {
		return fmt.Errorf("--limit must be greater than 0")
	}
	if *concurrency <= 0 {
		return fmt.Errorf("--concurrency must be greater than 0")
	}
	if *resyncAfter < 0 {
		return fmt.Errorf("--resync-after must be 0 or greater")
	}

	job := ingest.TweedeKamerMotionVotesIngest{
		Pool:        database.Pool,
		Client:      tweedekamer.NewClient(cfg.TweedeKamerODataBaseURL),
		Limit:       *limit,
		Concurrency: *concurrency,
		ResyncAfter: *resyncAfter,
	}
	return job.Run(ctx)
}

func runIngestMotionDocuments(ctx context.Context, cfg config.Config, database *db.DB, args []string) error {
	flags := flag.NewFlagSet("ingest tweedekamer motion-documents", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	limit := flags.Int("limit", 25, "number of motions to sync documents for")
	concurrency := flags.Int("concurrency", 4, "number of motions to sync in parallel")
	resyncAfter := flags.Duration("resync-after", 0, "also resync motions whose documents were synced before this duration, e.g. 168h; 0 means only unsynced")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *limit <= 0 {
		return fmt.Errorf("--limit must be greater than 0")
	}
	if *concurrency <= 0 {
		return fmt.Errorf("--concurrency must be greater than 0")
	}
	if *resyncAfter < 0 {
		return fmt.Errorf("--resync-after must be 0 or greater")
	}

	job := ingest.TweedeKamerMotionDocumentsIngest{
		Pool:        database.Pool,
		Client:      tweedekamer.NewClient(cfg.TweedeKamerODataBaseURL),
		Documents:   officielebekendmakingen.NewClient(),
		Limit:       *limit,
		Concurrency: *concurrency,
		ResyncAfter: *resyncAfter,
	}
	return job.Run(ctx)
}

func runSync(ctx context.Context, cfg config.Config, database *db.DB, args []string) error {
	if len(args) > 0 && args[0] == "openbesluitvorming" {
		return runSyncOpenBesluitvorming(ctx, cfg, database, args[1:])
	}
	if len(args) == 0 || args[0] != "tweedekamer" {
		return usage()
	}

	flags := flag.NewFlagSet("sync tweedekamer", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	motionMaxPages := flags.Int("motion-max-pages", cfg.TweedeKamerMaxPages, "maximum motion OData pages to process, 0 means all")
	motionBatchSize := flags.Int("motion-batch-size", cfg.TweedeKamerBatchSize, "motion records per OData page")
	partyMaxPages := flags.Int("party-max-pages", cfg.TweedeKamerMaxPages, "maximum party OData pages to process, 0 means all")
	partyBatchSize := flags.Int("party-batch-size", cfg.TweedeKamerBatchSize, "party records per OData page")
	partyLogoConcurrency := flags.Int("party-logo-concurrency", 4, "number of party logos to download in parallel")
	motionVoteLimit := flags.Int("motion-vote-limit", 100, "number of known motions to sync votes for")
	motionVoteConcurrency := flags.Int("motion-vote-concurrency", 4, "number of motions to sync votes for in parallel")
	motionVoteResyncAfter := flags.Duration("motion-vote-resync-after", 0, "also resync motions whose votes were synced before this duration, e.g. 168h; 0 means only unsynced")
	motionVoteResyncGrace := flags.Duration("motion-vote-resync-grace", cfg.SyncMotionVoteResyncGrace, "keep resyncing votes for settled motions until this long after their decision; 0 disables")
	motionVoteUnsettledGrace := flags.Duration("motion-vote-unsettled-grace", cfg.SyncMotionVoteUnsettledGrace, "keep resyncing votes for unsettled motions until this long after they were proposed; 0 disables")
	motionDocumentLimit := flags.Int("motion-document-limit", 100, "number of known motions to sync documents for")
	motionDocumentConcurrency := flags.Int("motion-document-concurrency", 4, "number of motions to sync documents for in parallel")
	motionDocumentResyncAfter := flags.Duration("motion-document-resync-after", 0, "also resync motions whose documents were synced before this duration, e.g. 168h; 0 means only unsynced")
	motionDocumentResyncGrace := flags.Duration("motion-document-resync-grace", cfg.SyncMotionDocumentResyncGrace, "retry motions that still have no bullet points, until this long after they were proposed; 0 disables")
	skipParties := flags.Bool("skip-parties", false, "skip party ingestion")
	skipMotions := flags.Bool("skip-motions", false, "skip motion ingestion")
	skipMotionVotes := flags.Bool("skip-motion-votes", false, "skip motion vote ingestion")
	skipMotionDocuments := flags.Bool("skip-motion-documents", false, "skip motion document ingestion")
	skipCategorize := flags.Bool("skip-categorize", false, "skip motion categorization")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usage()
	}
	if *motionMaxPages < 0 {
		return fmt.Errorf("--motion-max-pages must be 0 or greater")
	}
	if *motionBatchSize <= 0 {
		return fmt.Errorf("--motion-batch-size must be greater than 0")
	}
	if *partyMaxPages < 0 {
		return fmt.Errorf("--party-max-pages must be 0 or greater")
	}
	if *partyBatchSize <= 0 {
		return fmt.Errorf("--party-batch-size must be greater than 0")
	}
	if *partyLogoConcurrency <= 0 {
		return fmt.Errorf("--party-logo-concurrency must be greater than 0")
	}
	if *motionVoteLimit <= 0 {
		return fmt.Errorf("--motion-vote-limit must be greater than 0")
	}
	if *motionVoteConcurrency <= 0 {
		return fmt.Errorf("--motion-vote-concurrency must be greater than 0")
	}
	if *motionVoteResyncAfter < 0 {
		return fmt.Errorf("--motion-vote-resync-after must be 0 or greater")
	}
	if *motionVoteResyncGrace < 0 {
		return fmt.Errorf("--motion-vote-resync-grace must be 0 or greater")
	}
	if *motionVoteUnsettledGrace < 0 {
		return fmt.Errorf("--motion-vote-unsettled-grace must be 0 or greater")
	}
	if *motionDocumentLimit <= 0 {
		return fmt.Errorf("--motion-document-limit must be greater than 0")
	}
	if *motionDocumentConcurrency <= 0 {
		return fmt.Errorf("--motion-document-concurrency must be greater than 0")
	}
	if *motionDocumentResyncAfter < 0 {
		return fmt.Errorf("--motion-document-resync-after must be 0 or greater")
	}
	if *motionDocumentResyncGrace < 0 {
		return fmt.Errorf("--motion-document-resync-grace must be 0 or greater")
	}
	if *skipParties && *skipMotions && *skipMotionVotes && *skipMotionDocuments && *skipCategorize {
		return fmt.Errorf("sync has nothing to do when --skip-parties, --skip-motions, --skip-motion-votes, --skip-motion-documents, and --skip-categorize are set")
	}

	return syncTweedeKamer(ctx, cfg, database, tweedeKamerSyncSettings{
		PartyMaxPages:             *partyMaxPages,
		PartyBatchSize:            *partyBatchSize,
		PartyLogoConcurrency:      *partyLogoConcurrency,
		MotionMaxPages:            *motionMaxPages,
		MotionBatchSize:           *motionBatchSize,
		MotionVoteLimit:           *motionVoteLimit,
		MotionVoteConcurrency:     *motionVoteConcurrency,
		MotionVoteResyncAfter:     *motionVoteResyncAfter,
		MotionVoteResyncGrace:     *motionVoteResyncGrace,
		MotionVoteUnsettledGrace:  *motionVoteUnsettledGrace,
		MotionDocumentLimit:       *motionDocumentLimit,
		MotionDocumentConcurrency: *motionDocumentConcurrency,
		MotionDocumentResyncAfter: *motionDocumentResyncAfter,
		MotionDocumentResyncGrace: *motionDocumentResyncGrace,
		SkipParties:               *skipParties,
		SkipMotions:               *skipMotions,
		SkipMotionVotes:           *skipMotionVotes,
		SkipMotionDocuments:       *skipMotionDocuments,
		SkipCategorize:            *skipCategorize,
	})
}

type tweedeKamerSyncSettings struct {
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

func defaultSyncSettings(cfg config.Config) tweedeKamerSyncSettings {
	return tweedeKamerSyncSettings{
		PartyMaxPages:             cfg.TweedeKamerMaxPages,
		PartyBatchSize:            cfg.TweedeKamerBatchSize,
		PartyLogoConcurrency:      4,
		MotionMaxPages:            cfg.TweedeKamerMaxPages,
		MotionBatchSize:           cfg.TweedeKamerBatchSize,
		MotionVoteLimit:           cfg.SyncMotionVoteLimit,
		MotionVoteConcurrency:     4,
		MotionVoteResyncGrace:     cfg.SyncMotionVoteResyncGrace,
		MotionVoteUnsettledGrace:  cfg.SyncMotionVoteUnsettledGrace,
		MotionDocumentLimit:       cfg.SyncMotionDocumentLimit,
		MotionDocumentConcurrency: 4,
		MotionDocumentResyncGrace: cfg.SyncMotionDocumentResyncGrace,
	}
}

func syncTweedeKamer(ctx context.Context, cfg config.Config, database *db.DB, settings tweedeKamerSyncSettings) error {
	lastRunID := lastIngestionRunID(ctx, database)
	categorized := false
	defer func() { invalidateCacheIfChanged(ctx, database, lastRunID, categorized) }()
	client := tweedekamer.NewClient(cfg.TweedeKamerODataBaseURL)
	if !settings.SkipParties {
		fmt.Println("sync step=parties")
		job := ingest.TweedeKamerPartyIngest{
			Pool:          database.Pool,
			Client:        client,
			BatchSize:     settings.PartyBatchSize,
			MaxPages:      settings.PartyMaxPages,
			InitialSince:  cfg.TweedeKamerInitialSince,
			CursorOverlap: cfg.CursorOverlap,
		}
		if err := job.Run(ctx); err != nil {
			return err
		}

		// Logos only decorate the party pages, and only parties missing one cost
		// a request, so a failure here must not hold up the motions and votes
		// that the site actually depends on.
		fmt.Println("sync step=party-logos")
		logos := ingest.TweedeKamerPartyLogoIngest{
			Pool:        database.Pool,
			Client:      client,
			BatchSize:   settings.PartyBatchSize,
			Concurrency: settings.PartyLogoConcurrency,
		}
		if err := logos.Run(ctx); err != nil {
			if ctx.Err() != nil {
				return err
			}
			fmt.Printf("sync step=party-logos failed, continuing: %v\n", err)
		}
	}

	if !settings.SkipMotions {
		fmt.Println("sync step=motions")
		job := ingest.TweedeKamerMotionIngest{
			Pool:          database.Pool,
			Client:        client,
			BatchSize:     settings.MotionBatchSize,
			MaxPages:      settings.MotionMaxPages,
			InitialSince:  cfg.TweedeKamerInitialSince,
			CursorOverlap: cfg.CursorOverlap,
		}
		if err := job.Run(ctx); err != nil {
			return err
		}
	}

	if !settings.SkipMotionVotes {
		fmt.Println("sync step=motion-votes")
		job := ingest.TweedeKamerMotionVotesIngest{
			Pool:           database.Pool,
			Client:         client,
			Limit:          settings.MotionVoteLimit,
			Concurrency:    settings.MotionVoteConcurrency,
			ResyncAfter:    settings.MotionVoteResyncAfter,
			ResyncGrace:    settings.MotionVoteResyncGrace,
			UnsettledGrace: settings.MotionVoteUnsettledGrace,
		}
		if err := job.Run(ctx); err != nil {
			return err
		}
	}

	if !settings.SkipMotionDocuments {
		fmt.Println("sync step=motion-documents")
		job := ingest.TweedeKamerMotionDocumentsIngest{
			Pool:        database.Pool,
			Client:      client,
			Documents:   officielebekendmakingen.NewClient(),
			Limit:       settings.MotionDocumentLimit,
			Concurrency: settings.MotionDocumentConcurrency,
			ResyncAfter: settings.MotionDocumentResyncAfter,
			ResyncGrace: settings.MotionDocumentResyncGrace,
		}
		if err := job.Run(ctx); err != nil {
			return err
		}
	}

	if !settings.SkipCategorize {
		fmt.Println("sync step=categorize")
		stats, err := categorize.Run(ctx, database.Pool, categorize.Options{})
		if err != nil {
			return err
		}
		fmt.Printf("categorize complete seen=%d matched=%d assignments=%d\n", stats.MotionsSeen, stats.MotionsMatched, stats.Assignments)
		categorized = stats.Assignments > 0
	}

	fmt.Println("sync complete source=tweedekamer")
	return nil
}

func lastIngestionRunID(ctx context.Context, database *db.DB) int64 {
	var id int64
	if err := database.Pool.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM ingestion_runs`).Scan(&id); err != nil {
		return -1
	}
	return id
}

func invalidateCacheIfChanged(ctx context.Context, database *db.DB, afterRunID int64, extra bool) {
	changed := extra
	if !changed {
		err := database.Pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM ingestion_runs WHERE id > $1 AND records_changed > 0)
		`, afterRunID).Scan(&changed)
		if err != nil {
			changed = true
		}
	}
	if changed {
		cache.Global().Invalidate()
	}
}

// runPeriodicSync keeps the data fresh from inside the serve process, since the
// production deployment is a single container with no external cron. The first
// run starts shortly after boot; pipeline advisory locks prevent overlap with
// manual syncs.
func runPeriodicSync(ctx context.Context, cfg config.Config, database *db.DB) {
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		fmt.Printf("periodic sync start interval=%s\n", cfg.SyncInterval)
		if err := syncTweedeKamer(ctx, cfg, database, defaultSyncSettings(cfg)); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "periodic sync failed: %v\n", err)
		}
		if len(cfg.OpenBesluitvormingSources) > 0 && ctx.Err() == nil {
			if err := syncOpenBesluitvorming(ctx, cfg, database, cfg.OpenBesluitvormingSources, cfg.SyncMotionDocumentLimit); err != nil && ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "periodic council sync failed: %v\n", err)
			}
		}

		timer.Reset(cfg.SyncInterval)
	}
}

func runStatus(ctx context.Context, database *db.DB, args []string) error {
	if len(args) == 0 {
		return usage()
	}

	switch args[0] {
	case "ingestion-runs":
		return runStatusIngestionRuns(ctx, database, args[1:])
	case "summary":
		return runStatusSummary(ctx, database, args[1:])
	case "vote-backfill":
		return runStatusVoteBackfill(ctx, database, args[1:])
	case "openbesluitvorming":
		return runStatusOpenBesluitvorming(ctx, database, args[1:])
	default:
		return usage()
	}
}

func runStatusIngestionRuns(ctx context.Context, database *db.DB, args []string) error {
	flags := flag.NewFlagSet("status ingestion-runs", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	limit := flags.Int("limit", 10, "number of runs to show")
	pipeline := flags.String("pipeline", "", "filter by pipeline")
	failedOnly := flags.Bool("failed", false, "show failed runs only")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *limit <= 0 {
		return fmt.Errorf("--limit must be greater than 0")
	}

	rows, err := database.Pool.Query(ctx, `
		SELECT id,
		       source_key,
		       pipeline,
		       status,
		       cursor_saved,
		       stop_reason,
		       records_seen,
		       records_changed,
		       error_message,
		       started_at,
		       finished_at
		FROM ingestion_runs
		WHERE ($1::text = '' OR pipeline = $1)
		  AND ($2::boolean = false OR status = 'failed')
		ORDER BY started_at DESC
		LIMIT $3
	`, *pipeline, *failedOnly, *limit)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var id int64
		var sourceKey, pipeline, status string
		var cursorSaved bool
		var stopReason *string
		var recordsSeen, recordsChanged int
		var errorMessage *string
		var startedAt time.Time
		var finishedAt *time.Time
		if err := rows.Scan(&id, &sourceKey, &pipeline, &status, &cursorSaved, &stopReason, &recordsSeen, &recordsChanged, &errorMessage, &startedAt, &finishedAt); err != nil {
			return err
		}

		finished := "running"
		if finishedAt != nil {
			finished = finishedAt.Format(time.RFC3339)
		}
		errorText := ""
		if errorMessage != nil {
			errorText = " error=" + *errorMessage
		}
		stopText := ""
		if stopReason != nil && *stopReason != "" {
			stopText = " stop=" + *stopReason
		}
		fmt.Printf("#%d %s/%s %s seen=%d changed=%d cursor_saved=%t%s started=%s finished=%s%s\n",
			id,
			sourceKey,
			pipeline,
			status,
			recordsSeen,
			recordsChanged,
			cursorSaved,
			stopText,
			startedAt.Format(time.RFC3339),
			finished,
			errorText,
		)
	}
	return rows.Err()
}

func runStatusSummary(ctx context.Context, database *db.DB, args []string) error {
	if len(args) != 0 {
		return usage()
	}

	summary, err := status.LoadSummary(ctx, database.Pool)
	if err != nil {
		return err
	}

	fmt.Printf("parties=%d motions=%d motions_with_votes=%d motions_without_votes=%d motions_with_no_decisions=%d decisions=%d decisions_without_votes=%d votes=%d mistake_votes=%d deleted_votes=%d raw_records=%d\n",
		summary.Parties,
		summary.Motions,
		summary.MotionsWithVotes,
		summary.MotionsWithoutVotes,
		summary.MotionsWithNoDecisions,
		summary.Decisions,
		summary.DecisionsWithoutVotes,
		summary.Votes,
		summary.MistakeVotes,
		summary.DeletedVotes,
		summary.RawRecords,
	)
	return nil
}

func runStatusVoteBackfill(ctx context.Context, database *db.DB, args []string) error {
	flags := flag.NewFlagSet("status vote-backfill", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	resyncAfter := flags.Duration("resync-after", 0, "include motions whose votes were synced before this duration, e.g. 168h")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usage()
	}
	if *resyncAfter < 0 {
		return fmt.Errorf("--resync-after must be 0 or greater")
	}

	backfill, err := status.LoadVoteBackfill(ctx, database.Pool, *resyncAfter)
	if err != nil {
		return err
	}

	fmt.Printf("total=%d synced=%d unsynced=%d eligible=%d oldest_synced=%s newest_synced=%s resync_before=%s\n",
		backfill.TotalMotions,
		backfill.SyncedMotions,
		backfill.UnsyncedMotions,
		backfill.EligibleMotions,
		formatOptionalTime(backfill.OldestVotesSynced),
		formatOptionalTime(backfill.NewestVotesSynced),
		formatOptionalTime(backfill.ResyncBefore),
	)
	return nil
}

func formatOptionalTime(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.Format(time.RFC3339)
}

func usage() error {
	return fmt.Errorf(`usage:
  partijgedrag migrate
  partijgedrag ingest tweedekamer parties [--max-pages=N] [--batch-size=N] [--since=RFC3339] [--reset-cursor]
  partijgedrag ingest tweedekamer party-logos [--batch-size=N] [--concurrency=N] [--resync-after=720h]
  partijgedrag ingest tweedekamer motions [--max-pages=N] [--batch-size=N] [--since=RFC3339] [--reset-cursor]
  partijgedrag ingest tweedekamer motion-votes [--limit=N] [--concurrency=N] [--resync-after=168h]
  partijgedrag ingest tweedekamer motion-documents [--limit=N] [--concurrency=N] [--resync-after=168h]
  partijgedrag sync tweedekamer [--party-max-pages=N] [--party-batch-size=N] [--party-logo-concurrency=N] [--motion-max-pages=N] [--motion-batch-size=N] [--motion-vote-limit=N] [--motion-vote-concurrency=N] [--motion-vote-resync-after=168h] [--motion-document-limit=N] [--motion-document-concurrency=N] [--motion-document-resync-after=168h] [--skip-parties] [--skip-motions] [--skip-motion-votes] [--skip-motion-documents] [--skip-categorize]
  partijgedrag ingest openbesluitvorming motions --source=KEY [--max-pages=N] [--page-size=N] [--reset-cursor]
  partijgedrag ingest openbesluitvorming motion-documents --source=KEY [--limit=N] [--reparse]
  partijgedrag sync openbesluitvorming [--source=KEY[,KEY...]] [--document-limit=N]
  partijgedrag maintenance fail-stale-runs [--older-than=1h] [--limit=N] [--apply]
  partijgedrag maintenance categorize [--jurisdiction=KEY] [--batch-size=N] [--max-motions=N] [--recategorize]
  partijgedrag status ingestion-runs [--limit=N] [--pipeline=NAME] [--failed]
  partijgedrag status summary
  partijgedrag status vote-backfill [--resync-after=168h]
  partijgedrag status openbesluitvorming --source=KEY [--spellings]
  partijgedrag inspect motion MOTION_KEY
  partijgedrag serve`)
}
