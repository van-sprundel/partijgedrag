package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/source/tweedekamer"
)

const (
	tweedeKamerSourceKey = "tweedekamer-odata-v2"
	motionsPipeline      = "motions.raw"
	zaakCollection       = "Zaak"
)

type TweedeKamerMotionIngest struct {
	Pool          *pgxpool.Pool
	Client        *tweedekamer.Client
	BatchSize     int
	MaxPages      int
	InitialSince  time.Time
	CursorOverlap time.Duration
	SinceOverride *time.Time
	ResetCursor   bool
}

func (ingest TweedeKamerMotionIngest) Run(ctx context.Context) error {
	return odataFeed[tweedekamer.MotionRecord]{
		pool:     ingest.Pool,
		pipeline: motionsPipeline,
		options: feedOptions{
			BatchSize:     ingest.BatchSize,
			MaxPages:      ingest.MaxPages,
			InitialSince:  ingest.InitialSince,
			CursorOverlap: ingest.CursorOverlap,
			SinceOverride: ingest.SinceOverride,
			ResetCursor:   ingest.ResetCursor,
		},
		fetch: func(ctx context.Context, since time.Time, top, skip int, nextURL string) ([]tweedekamer.MotionRecord, string, error) {
			page, err := ingest.Client.FetchChangedMotions(ctx, since, top, skip, nextURL)
			return page.Records, page.NextURL, err
		},
		store:     ingest.storeMotionRecord,
		updatedAt: func(record tweedekamer.MotionRecord) *time.Time { return timePtr(record.ApiGewijzigdOp) },
	}.run(ctx)
}

func (ingest TweedeKamerMotionIngest) storeMotionRecord(
	ctx context.Context,
	jurisdictionKey string,
	record tweedekamer.MotionRecord,
) (bool, error) {
	tx, err := ingest.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	raw := projectMotionRaw(record)
	motion := projectMotion(jurisdictionKey, record)

	tag, err := tx.Exec(ctx, `
		INSERT INTO raw_records (
			source_key,
			collection,
			source_id,
			source_updated_at,
			source_deleted,
			payload,
			payload_hash
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (source_key, collection, source_id)
		DO UPDATE SET source_updated_at = EXCLUDED.source_updated_at,
		              source_deleted = EXCLUDED.source_deleted,
		              payload = EXCLUDED.payload,
		              payload_hash = EXCLUDED.payload_hash,
		              last_seen_at = now()
		WHERE raw_records.payload_hash IS DISTINCT FROM EXCLUDED.payload_hash
		   OR raw_records.source_updated_at IS DISTINCT FROM EXCLUDED.source_updated_at
		   OR raw_records.source_deleted IS DISTINCT FROM EXCLUDED.source_deleted
	`, tweedeKamerSourceKey, raw.Collection, raw.SourceID, raw.SourceUpdatedAt, raw.SourceDeleted, string(raw.Payload), raw.PayloadHash)
	if err != nil {
		return false, err
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO motions (
			motion_key,
			source_key,
			jurisdiction_key,
			source_id,
			number,
			title,
			subject,
			status,
			kind,
			parliamentary_year,
			proposed_at,
			source_updated_at,
			source_deleted,
			raw_collection,
			updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, now())
		ON CONFLICT (source_key, source_id)
		DO UPDATE SET number = EXCLUDED.number,
		              title = EXCLUDED.title,
		              subject = EXCLUDED.subject,
		              status = EXCLUDED.status,
		              kind = EXCLUDED.kind,
		              parliamentary_year = EXCLUDED.parliamentary_year,
		              proposed_at = EXCLUDED.proposed_at,
		              source_updated_at = EXCLUDED.source_updated_at,
		              source_deleted = EXCLUDED.source_deleted,
		              updated_at = now()
	`, motion.MotionKey, motion.SourceKey, motion.JurisdictionKey, motion.SourceID, motion.Number, motion.Title, motion.Subject, motion.Status, motion.Kind, motion.ParliamentaryYear, motion.ProposedAt, motion.SourceUpdatedAt, motion.SourceDeleted, motion.RawCollection)
	if err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, err
	}

	return tag.RowsAffected() > 0, nil
}

func title(record tweedekamer.MotionRecord) *string {
	for _, value := range []*string{record.Titel, record.Citeertitel, record.Onderwerp} {
		if value != nil && *value != "" {
			return value
		}
	}
	return nil
}

func proposedAt(record tweedekamer.MotionRecord) *time.Time {
	return timePtr(record.GestartOp)
}

func timePtr(value *tweedekamer.Time) *time.Time {
	if value == nil {
		return nil
	}
	return &value.Time
}

func motionKey(sourceID string) string {
	return tweedeKamerSourceKey + ":" + sourceID
}

func hashBytes(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}
