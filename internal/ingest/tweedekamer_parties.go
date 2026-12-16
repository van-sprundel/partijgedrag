package ingest

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/source/tweedekamer"
)

const (
	partiesPipeline   = "parties.raw"
	fractieCollection = "Fractie"
)

type TweedeKamerPartyIngest struct {
	Pool          *pgxpool.Pool
	Client        *tweedekamer.Client
	BatchSize     int
	MaxPages      int
	InitialSince  time.Time
	CursorOverlap time.Duration
	SinceOverride *time.Time
	ResetCursor   bool
}

func (ingest TweedeKamerPartyIngest) Run(ctx context.Context) error {
	return odataFeed[tweedekamer.PartyRecord]{
		pool:     ingest.Pool,
		pipeline: partiesPipeline,
		label:    "parties ",
		options: feedOptions{
			BatchSize:     ingest.BatchSize,
			MaxPages:      ingest.MaxPages,
			InitialSince:  ingest.InitialSince,
			CursorOverlap: ingest.CursorOverlap,
			SinceOverride: ingest.SinceOverride,
			ResetCursor:   ingest.ResetCursor,
		},
		fetch: func(ctx context.Context, since time.Time, top, skip int, nextURL string) ([]tweedekamer.PartyRecord, string, error) {
			page, err := ingest.Client.FetchChangedParties(ctx, since, top, skip, nextURL)
			return page.Records, page.NextURL, err
		},
		store:     ingest.storePartyRecord,
		updatedAt: func(record tweedekamer.PartyRecord) *time.Time { return timePtr(record.ApiGewijzigdOp) },
	}.run(ctx)
}

func (ingest TweedeKamerPartyIngest) storePartyRecord(
	ctx context.Context,
	jurisdictionKey string,
	record tweedekamer.PartyRecord,
) (bool, error) {
	tx, err := ingest.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	raw := projectPartyRaw(record)
	party := projectParty(jurisdictionKey, record)

	rawChanged, err := storeRawRecord(ctx, tx, raw)
	if err != nil {
		return false, err
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO parties (
			party_key,
			source_key,
			jurisdiction_key,
			source_id,
			number,
			short_name,
			name,
			name_en,
			seats,
			electoral_votes,
			active_from,
			active_to,
			source_updated_at,
			source_deleted,
			raw_collection,
			updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::timestamptz::date, $12::timestamptz::date, $13, $14, $15, now())
		ON CONFLICT (source_key, source_id)
		DO UPDATE SET number = EXCLUDED.number,
		              short_name = EXCLUDED.short_name,
		              name = EXCLUDED.name,
		              name_en = EXCLUDED.name_en,
		              seats = EXCLUDED.seats,
		              electoral_votes = EXCLUDED.electoral_votes,
		              active_from = EXCLUDED.active_from,
		              active_to = EXCLUDED.active_to,
		              source_updated_at = EXCLUDED.source_updated_at,
		              source_deleted = EXCLUDED.source_deleted,
		              updated_at = now()
	`, party.PartyKey, party.SourceKey, party.JurisdictionKey, party.SourceID, party.Number, party.ShortName, party.Name, party.NameEN, party.Seats, party.ElectoralVotes, party.ActiveFrom, party.ActiveTo, party.SourceUpdatedAt, party.SourceDeleted, party.RawCollection)
	if err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, err
	}

	return rawChanged, nil
}
