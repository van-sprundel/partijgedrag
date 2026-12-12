package analysis

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type MotionListOptions struct {
	Jurisdiction string
	Search       string
	WithVotes    bool
	Category     string
	Limit        int
	Offset       int
}

type Motion struct {
	Jurisdiction      string
	DecisionType      *string
	MotionKey         string
	SourceID          string
	Number            *string
	Title             *string
	Subject           *string
	Status            *string
	Kind              *string
	ParliamentaryYear *string
	ProposedAt        *time.Time
	SourceUpdatedAt   *time.Time
	SourceDeleted     bool
	VotesSyncedAt     *time.Time
	BulletPoints      []string
	DocumentURL       *string
	DecisionCount     int
	VoteCount         int
	VotesFor          int
	VotesAgainst      int
}

const outcomeQuery = `
 SELECT decision_type FROM decisions
 WHERE motion_key = p.motion_key AND source_deleted = false
   AND (decision_type LIKE 'Stemmen - %' OR decision_type IN
        ('Overgenomen', 'Termijn - vervallen in verband met verstrijken termijn',
         'aangenomen','verworpen','ingetrokken','aangehouden','staken'))
 ORDER BY source_updated_at DESC NULLS LAST, decision_order DESC NULLS LAST, decision_key
 LIMIT 1`

func (m Motion) Outcome() string {
	var decision string
	if m.DecisionType != nil {
		decision = *m.DecisionType
	}
	switch strings.TrimPrefix(decision, "Stemmen - ") {
	case "aangenomen":
		return "Aangenomen"
	case "verworpen":
		return "Verworpen"
	case "ingetrokken", "ingetrokken (al tijdens debat)":
		return "Ingetrokken"
	case "aangehouden":
		return "Aangehouden"
	case "staken":
		return "Stemmen staken"
	case "Overgenomen":
		return "Overgenomen"
	case "Termijn - vervallen in verband met verstrijken termijn":
		return "Vervallen"
	}
	if m.Status != nil {
		return *m.Status
	}
	return ""
}

const motionSelect = `
		SELECT p.motion_key,
		       p.source_id,
		       p.number,
		       p.title,
		       p.subject,
		       p.status,
		       p.kind,
		       p.parliamentary_year,
		       p.proposed_at,
		       p.source_updated_at,
		       p.source_deleted,
		       p.votes_synced_at,
		       (SELECT count(*)::int
		          FROM decisions d
		         WHERE d.motion_key = p.motion_key AND d.source_deleted = false) AS decision_count,
		       (SELECT count(*)::int
		          FROM votes v
		         WHERE v.motion_key = p.motion_key AND v.source_deleted = false) AS vote_count,
		       (SELECT COALESCE(SUM(CASE WHEN v.person_source_id IS NULL THEN COALESCE(v.party_size, 1) ELSE 1 END), 0)::int
		          FROM votes v
		         WHERE v.motion_key = p.motion_key AND v.source_deleted = false AND v.mistake = false AND v.vote_type = 'Voor') AS votes_for,
		       (SELECT COALESCE(SUM(CASE WHEN v.person_source_id IS NULL THEN COALESCE(v.party_size, 1) ELSE 1 END), 0)::int
		          FROM votes v
		         WHERE v.motion_key = p.motion_key AND v.source_deleted = false AND v.mistake = false AND v.vote_type = 'Tegen') AS votes_against,
		       p.jurisdiction_key,
		       (` + outcomeQuery + `)`

func scanMotion(row pgx.Row, extra ...any) (Motion, error) {
	var m Motion
	columns := []any{&m.MotionKey, &m.SourceID, &m.Number, &m.Title, &m.Subject,
		&m.Status, &m.Kind, &m.ParliamentaryYear, &m.ProposedAt, &m.SourceUpdatedAt,
		&m.SourceDeleted, &m.VotesSyncedAt, &m.DecisionCount, &m.VoteCount, &m.VotesFor,
		&m.VotesAgainst, &m.Jurisdiction, &m.DecisionType}
	err := row.Scan(append(columns, extra...)...)
	return m, err
}

func LoadMotions(ctx context.Context, pool *pgxpool.Pool, options MotionListOptions) ([]Motion, int, error) {
	rows, err := pool.Query(ctx, `
		WITH paged AS (
			SELECT m.motion_key, m.source_id, m.jurisdiction_key, m.number, m.title,
			       m.subject, m.status, m.kind, m.parliamentary_year, m.proposed_at,
			       m.source_updated_at, m.source_deleted, m.votes_synced_at,
			       count(*) OVER ()::int AS total
			FROM motions m
			WHERE m.jurisdiction_key = $1
			  AND m.source_deleted = false
			  AND (
			    $2::text = ''
			    OR m.title ILIKE '%' || $2 || '%'
			    OR m.subject ILIKE '%' || $2 || '%'
			    OR m.number ILIKE '%' || $2 || '%'
			    OR m.document_url ILIKE '%/kst-%' || $2 || '%'
			  )
			  AND (
			    $6::text = ''
			    OR EXISTS (
			      SELECT 1
			      FROM motion_categories mc
			      WHERE mc.motion_key = m.motion_key
			        AND mc.category_key = $6
			    )
			  )
			  AND ($5::boolean = false
			       OR EXISTS (
			         SELECT 1
			         FROM votes v
			         WHERE v.motion_key = m.motion_key
			           AND v.source_deleted = false
			       ))
			ORDER BY proposed_at DESC NULLS LAST, source_updated_at DESC NULLS LAST, motion_key
			LIMIT $3 OFFSET $4
		)
		`+motionSelect+`, p.total
		FROM paged p
		ORDER BY p.proposed_at DESC NULLS LAST, p.source_updated_at DESC NULLS LAST, p.motion_key
	`, options.Jurisdiction, strings.TrimSpace(options.Search), options.Limit, options.Offset, options.WithVotes, options.Category)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	motions := []Motion{}
	total := 0
	for rows.Next() {
		motion, err := scanMotion(rows, &total)
		if err != nil {
			return nil, 0, err
		}
		motions = append(motions, motion)
	}
	return motions, total, rows.Err()
}

func LoadMotion(ctx context.Context, pool *pgxpool.Pool, key string) (Motion, error) {
	row := pool.QueryRow(ctx, motionSelect+`, p.bullet_points, p.document_url
		FROM motions p WHERE p.motion_key = $1
	`, key)
	var bullets []string
	var documentURL *string
	m, err := scanMotion(row, &bullets, &documentURL)
	m.BulletPoints = bullets
	m.DocumentURL = documentURL
	return m, err
}
