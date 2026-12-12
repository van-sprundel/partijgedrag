package analysis

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/cache"
)

type VotingCompassPosition struct {
	PartySourceID *string
	PartyName     string
	Position      string
}

type VotingCompassMotion struct {
	MotionKey    string
	Number       *string
	Title        *string
	Subject      *string
	ProposedAt   *time.Time
	BulletPoints []string
	DocumentURL  *string
	Positions    []VotingCompassPosition
}

type VotingCompassOptions struct {
	Jurisdiction string
	DateFrom     *time.Time
	DateTo       *time.Time
	Limit        int
	MinParties   int
	ExcludeKeys  []string
	// CategoryKeys keeps only motions tagged with at least one of these categories.
	CategoryKeys []string
	// PartySourceIDs keeps only motions where the selected parties (two or more)
	// did not all vote the same way.
	PartySourceIDs []string
}

const longAskChars = 350

const AskBulletPattern = `^(verzoekt|vraagt|draagt|roept|geeft|verzoeken|vragen|dragen|roepen|geven)\M`

func LoadVotingCompassMotions(ctx context.Context, pool *pgxpool.Pool, options VotingCompassOptions) ([]VotingCompassMotion, error) {
	jurisdiction := options.Jurisdiction
	if jurisdiction == "" {
		jurisdiction = "nl-tweede-kamer"
	}
	limit := options.Limit
	if limit <= 0 {
		limit = 12
	}
	if limit > 50 {
		limit = 50
	}
	minParties := options.MinParties
	if minParties <= 0 {
		minParties = 8
	}
	excludeKeys := options.ExcludeKeys
	if excludeKeys == nil {
		excludeKeys = []string{}
	}
	categoryKeys := options.CategoryKeys
	if categoryKeys == nil {
		categoryKeys = []string{}
	}
	partySourceIDs := options.PartySourceIDs
	if partySourceIDs == nil {
		partySourceIDs = []string{}
	}

	// Only cache reusable first pages. Each continuation has a different,
	// potentially large list of already seen motions.
	cacheKey := ""
	if len(excludeKeys) == 0 && len(categoryKeys) == 0 && len(partySourceIDs) == 0 {
		cacheKey = fmt.Sprintf("analysis:voting_compass_motions:%s:%s:%s:%d:%d", jurisdiction, formatOptTime(options.DateFrom), formatOptTime(options.DateTo), limit, minParties)
		if cached, ok := cache.Global().Get(cacheKey); ok {
			return copyVotingCompassMotions(cached.([]VotingCompassMotion)), nil
		}
	}

	rows, err := pool.Query(ctx, `
		WITH candidates AS (
			SELECT m.motion_key,
			       m.number,
			       m.title,
			       m.subject,
			       m.proposed_at,
			       m.bullet_points,
			       m.document_url,
			       (SELECT COALESCE(SUM(length(bullet)), 0)
			        FROM jsonb_array_elements_text(m.bullet_points) AS bullet
			        WHERE bullet ~* $10) > $9 AS long_ask
			FROM motions m
			WHERE m.jurisdiction_key = $1
			  AND m.source_deleted = false
			  AND m.votes_synced_at IS NOT NULL
			  AND m.bullet_points IS NOT NULL
			  AND jsonb_array_length(m.bullet_points) > 0
			  AND EXISTS (
			      SELECT 1 FROM jsonb_array_elements_text(m.bullet_points) AS bullet
			      WHERE bullet ~* $10
			  )
			  AND ($2::timestamptz IS NULL OR m.proposed_at >= $2)
			  AND ($3::timestamptz IS NULL OR m.proposed_at < $3)
			  -- Open Besluitvorming can carry a council motion twice, each copy
			  -- with its own document and the same votes. Keep the first copy.
			  -- Not for the Kamer: there title is the dossier, shared by many motions.
			  AND ($1 = 'nl-tweede-kamer' OR NOT EXISTS (
			      SELECT 1 FROM motions twin
			      WHERE twin.jurisdiction_key = m.jurisdiction_key
			        AND twin.title = m.title
			        -- Copies can differ in time of day: the meeting date alone
			        -- for one, the start of the meeting for the other.
			        AND (twin.proposed_at AT TIME ZONE 'Europe/Amsterdam')::date = (m.proposed_at AT TIME ZONE 'Europe/Amsterdam')::date
			        AND twin.motion_key < m.motion_key
			        AND twin.source_deleted = false
			        AND twin.votes_synced_at IS NOT NULL
			        AND twin.bullet_points IS NOT NULL
			        AND NOT EXISTS (
			            (SELECT v.person_source_id, v.party_source_id, v.vote_type FROM votes v
			             WHERE v.motion_key = m.motion_key AND v.source_deleted = false AND v.mistake = false
			             EXCEPT
			             SELECT v.person_source_id, v.party_source_id, v.vote_type FROM votes v
			             WHERE v.motion_key = twin.motion_key AND v.source_deleted = false AND v.mistake = false)
			            UNION ALL
			            (SELECT v.person_source_id, v.party_source_id, v.vote_type FROM votes v
			             WHERE v.motion_key = twin.motion_key AND v.source_deleted = false AND v.mistake = false
			             EXCEPT
			             SELECT v.person_source_id, v.party_source_id, v.vote_type FROM votes v
			             WHERE v.motion_key = m.motion_key AND v.source_deleted = false AND v.mistake = false)
			        )
			  ))
			  AND (cardinality($6::text[]) = 0 OR m.motion_key <> ALL($6))
			  AND (cardinality($7::text[]) = 0 OR EXISTS (
			      SELECT 1 FROM motion_categories mc
			      WHERE mc.motion_key = m.motion_key
			        AND mc.category_key = ANY($7)
			  ))
			  -- Check before LIMIT so undecided motions cannot fill the pool.
			  -- A dissenting member alone is not a disagreement between parties.
			  AND (SELECT COUNT(*) >= $4 AND (
			           cardinality($8::text[]) < 2 OR
			           COUNT(DISTINCT pos.position) FILTER (WHERE pos.party_source_id = ANY($8)) > 1)
			       FROM (`+compassPositions+`) pos)
			ORDER BY m.proposed_at DESC NULLS LAST, m.motion_key
			LIMIT $5 * 5
		),
		eligible_motions AS (
			SELECT * FROM candidates
			ORDER BY long_ask, proposed_at DESC NULLS LAST, motion_key
			LIMIT $5
		)
		SELECT m.motion_key,
		       m.number,
		       m.title,
		       m.subject,
		       m.proposed_at,
		       m.bullet_points,
		       m.document_url,
		       pp.party_source_id,
		       pp.party_name,
		       pp.position
		FROM eligible_motions m
		CROSS JOIN LATERAL (`+compassPositions+`) pp
		ORDER BY m.long_ask, m.proposed_at DESC NULLS LAST, m.motion_key, pp.party_name
	`, jurisdiction, options.DateFrom, options.DateTo, minParties, limit, excludeKeys, categoryKeys, partySourceIDs, longAskChars, AskBulletPattern)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	motionIndex := map[string]int{}
	motions := []VotingCompassMotion{}
	for rows.Next() {
		var motion VotingCompassMotion
		var position VotingCompassPosition
		if err := rows.Scan(
			&motion.MotionKey,
			&motion.Number,
			&motion.Title,
			&motion.Subject,
			&motion.ProposedAt,
			&motion.BulletPoints,
			&motion.DocumentURL,
			&position.PartySourceID,
			&position.PartyName,
			&position.Position,
		); err != nil {
			return nil, err
		}

		index, ok := motionIndex[motion.MotionKey]
		if !ok {
			index = len(motions)
			motionIndex[motion.MotionKey] = index
			motions = append(motions, motion)
		}
		motions[index].Positions = append(motions[index].Positions, position)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if cacheKey != "" {
		cache.Global().Set(cacheKey, copyVotingCompassMotions(motions))
	}
	return motions, nil
}

func copyVotingCompassMotions(src []VotingCompassMotion) []VotingCompassMotion {
	if src == nil {
		return nil
	}
	dst := make([]VotingCompassMotion, len(src))
	copy(dst, src)
	return dst
}
