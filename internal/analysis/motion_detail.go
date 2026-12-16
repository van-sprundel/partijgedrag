package analysis

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/politics"
)

// seatCount counts a fractie-level vote as the fractie's seats and a member vote as one.
const seatCount = `CASE WHEN v.person_source_id IS NULL THEN COALESCE(v.party_size, 1) ELSE 1 END`

const countedVote = `v.source_deleted = false AND v.mistake = false AND v.vote_type IN ('Voor', 'Tegen')`

type PartyTally struct {
	PartySourceID *string
	PartyName     string
	Position      string
	VotesFor      int
	VotesAgainst  int
	TotalVotes    int
}

func LoadPartyTallies(ctx context.Context, pool *pgxpool.Pool, motionKey string) ([]PartyTally, error) {
	rows, err := pool.Query(ctx, `
		SELECT v.party_source_id,
		       COALESCE(v.party_name, v.actor_name, v.party_source_id, 'unknown') AS party_name,
		       COALESCE(SUM(`+seatCount+`) FILTER (WHERE v.vote_type = 'Voor'), 0)::int,
		       COALESCE(SUM(`+seatCount+`) FILTER (WHERE v.vote_type = 'Tegen'), 0)::int,
		       SUM(`+seatCount+`)::int
		FROM votes v
		WHERE v.motion_key = $1 AND `+countedVote+`
		GROUP BY v.party_source_id, COALESCE(v.party_name, v.actor_name, v.party_source_id, 'unknown')
		ORDER BY party_name
	`, motionKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tallies := []PartyTally{}
	for rows.Next() {
		var tally PartyTally
		if err := rows.Scan(&tally.PartySourceID, &tally.PartyName, &tally.VotesFor, &tally.VotesAgainst, &tally.TotalVotes); err != nil {
			return nil, err
		}
		tally.Position = string(politics.PartyPosition(tally.VotesFor, tally.VotesAgainst))
		tallies = append(tallies, tally)
	}
	return tallies, rows.Err()
}

type Decision struct {
	DecisionKey   string
	SourceID      string
	DecisionType  *string
	DecisionText  *string
	Status        *string
	DecisionOrder *int
	VoteCount     int
	MistakeCount  int
}

func LoadDecisions(ctx context.Context, pool *pgxpool.Pool, motionKey string) ([]Decision, error) {
	rows, err := pool.Query(ctx, `
		SELECT d.decision_key,
		       d.source_id,
		       d.decision_type,
		       d.decision_text,
		       d.status,
		       d.decision_order,
		       count(v.vote_key) FILTER (WHERE v.source_deleted = false)::int AS vote_count,
		       count(v.vote_key) FILTER (WHERE v.source_deleted = false AND v.mistake = true)::int AS mistake_count
		FROM decisions d
		LEFT JOIN votes v ON v.decision_key = d.decision_key
		WHERE d.motion_key = $1
		  AND d.source_deleted = false
		GROUP BY d.decision_key
		ORDER BY d.decision_order NULLS LAST, d.source_updated_at NULLS LAST
	`, motionKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	decisions := []Decision{}
	for rows.Next() {
		var d Decision
		if err := rows.Scan(&d.DecisionKey, &d.SourceID, &d.DecisionType, &d.DecisionText, &d.Status, &d.DecisionOrder, &d.VoteCount, &d.MistakeCount); err != nil {
			return nil, err
		}
		decisions = append(decisions, d)
	}
	return decisions, rows.Err()
}

type MotionCategory struct {
	CategoryKey string
	Name        string
	Kind        string
}

func LoadMotionCategories(ctx context.Context, pool *pgxpool.Pool, motionKey string) ([]MotionCategory, error) {
	rows, err := pool.Query(ctx, `
		SELECT c.category_key, c.name, c.kind
		FROM motion_categories mc
		JOIN categories c ON c.category_key = mc.category_key
		WHERE mc.motion_key = $1
		ORDER BY c.kind, c.name
	`, motionKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	categories := []MotionCategory{}
	for rows.Next() {
		var category MotionCategory
		if err := rows.Scan(&category.CategoryKey, &category.Name, &category.Kind); err != nil {
			return nil, err
		}
		categories = append(categories, category)
	}
	return categories, rows.Err()
}

type VotedMotion struct {
	MotionKey    string
	Number       *string
	Title        *string
	Subject      *string
	ProposedAt   *time.Time
	VotesFor     int
	VotesAgainst int
}

func LoadRecentVotedMotions(ctx context.Context, pool *pgxpool.Pool, jurisdiction string, limit int) ([]VotedMotion, error) {
	rows, err := pool.Query(ctx, `
		WITH recent AS (
			SELECT motion_key, number, title, subject, proposed_at, source_updated_at
			FROM motions
			WHERE jurisdiction_key = $1
			  AND source_deleted = false
			  AND EXISTS (SELECT 1 FROM votes v WHERE v.motion_key = motions.motion_key AND `+countedVote+`)
			ORDER BY proposed_at DESC NULLS LAST, source_updated_at DESC NULLS LAST, motion_key
			LIMIT $2
		)
		SELECT m.motion_key,
		       m.number,
		       m.title,
		       m.subject,
		       m.proposed_at,
		       COALESCE(SUM(`+seatCount+`) FILTER (WHERE v.vote_type = 'Voor'), 0)::int,
		       COALESCE(SUM(`+seatCount+`) FILTER (WHERE v.vote_type = 'Tegen'), 0)::int
		FROM recent m
		JOIN votes v ON v.motion_key = m.motion_key AND `+countedVote+`
		GROUP BY m.motion_key, m.number, m.title, m.subject, m.proposed_at, m.source_updated_at
		ORDER BY m.proposed_at DESC NULLS LAST, m.source_updated_at DESC NULLS LAST, m.motion_key
	`, jurisdiction, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	motions := []VotedMotion{}
	for rows.Next() {
		var motion VotedMotion
		if err := rows.Scan(&motion.MotionKey, &motion.Number, &motion.Title, &motion.Subject, &motion.ProposedAt, &motion.VotesFor, &motion.VotesAgainst); err != nil {
			return nil, err
		}
		motions = append(motions, motion)
	}
	return motions, rows.Err()
}

func LoadMotionDateRange(ctx context.Context, pool *pgxpool.Pool, jurisdiction string) (first, last *time.Time, err error) {
	err = pool.QueryRow(ctx, `
		SELECT min(proposed_at), max(proposed_at)
		FROM motions
		WHERE jurisdiction_key = $1 AND source_deleted = false
	`, jurisdiction).Scan(&first, &last)
	return first, last, err
}

type PartyLogo struct {
	Data        []byte
	ContentType *string
	SyncedAt    *time.Time
}

func LoadPartyLogo(ctx context.Context, pool *pgxpool.Pool, jurisdiction, sourceID string) (PartyLogo, error) {
	var logo PartyLogo
	err := pool.QueryRow(ctx, `
		SELECT logo_data, logo_content_type, logo_synced_at
		FROM parties
		WHERE jurisdiction_key = $1 AND source_id = $2 AND logo_data IS NOT NULL
	`, jurisdiction, sourceID).Scan(&logo.Data, &logo.ContentType, &logo.SyncedAt)
	return logo, err
}
