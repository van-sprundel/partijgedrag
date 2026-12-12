package analysis

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/politics"
)

// CouncilKind is a kind of elected body below the Kamer: gemeenteraad,
// Provinciale Staten or the algemeen bestuur of a waterschap.
type CouncilKind struct {
	Kind      string // jurisdictions.kind
	Path      string // first URL segment: /provincie/limburg
	KeyPrefix string // jurisdiction key prefix; the rest is the slug
	// TermStart is when the sitting members took office, for kinds that all
	// elect on one day. Zero means it is derived from the fracties.
	TermStart time.Time
}

// Provinciale Staten and the waterschappen were elected on 15 March 2023 and
// installed on 30 March. Move this to the new installation date once the
// March 2027 elections have been held.
var nationalTermStart = time.Date(2023, time.March, 30, 0, 0, 0, 0, politics.Amsterdam)

var (
	Municipality = CouncilKind{Kind: "municipality", Path: "gemeente", KeyPrefix: "nl-gemeente-"}
	Province     = CouncilKind{Kind: "province", Path: "provincie", KeyPrefix: "nl-provincie-", TermStart: nationalTermStart}
	WaterBoard   = CouncilKind{Kind: "water_board", Path: "waterschap", KeyPrefix: "nl-waterschap-", TermStart: nationalTermStart}

	CouncilKinds = []CouncilKind{Province, WaterBoard, Municipality}
)

func councilKindOf(kind string) (CouncilKind, bool) {
	for _, candidate := range CouncilKinds {
		if candidate.Kind == kind {
			return candidate, true
		}
	}
	return CouncilKind{}, false
}

type Council struct {
	JurisdictionKey string
	Kind            CouncilKind
	Name            string
	Since           *time.Time
}

// Slug is the council's part of its URL.
func (council Council) Slug() string {
	return strings.TrimPrefix(council.JurisdictionKey, council.Kind.KeyPrefix)
}

// URL is where the council's stemwijzer lives.
func (council Council) URL() string {
	return "/" + council.Kind.Path + "/" + council.Slug() + "/stemwijzer"
}

func (council Council) MotionsURL() string {
	return "/" + council.Kind.Path + "/" + council.Slug() + "/moties"
}

// Body names who voted: "de gemeenteraad van Utrecht".
func (council Council) Body() string {
	switch council.Kind.Kind {
	case Province.Kind:
		return "Provinciale Staten van " + council.Name
	case WaterBoard.Kind:
		return "het algemeen bestuur van " + council.Name
	}
	return "de gemeenteraad van " + council.Name
}

// Short names the body in a label: "gemeenteraad Utrecht".
func (council Council) Short() string {
	switch council.Kind.Kind {
	case Province.Kind:
		return "Provinciale Staten " + council.Name
	case WaterBoard.Kind:
		return council.Name
	}
	return "gemeenteraad " + council.Name
}

// Chamber is how a sentence refers back to the body: "in de raad".
func (council Council) Chamber() string {
	switch council.Kind.Kind {
	case Province.Kind:
		return "de Staten"
	case WaterBoard.Kind:
		return "het algemeen bestuur"
	}
	return "de raad"
}

// Current names the sitting body: "de huidige raad".
func (council Council) Current() string {
	switch council.Kind.Kind {
	case Province.Kind:
		return "de huidige Staten"
	case WaterBoard.Kind:
		return "het huidige bestuur"
	}
	return "de huidige raad"
}

const councilSeatShare = 0.9

// CouncilSummary describes a council on its kind's index page.
type CouncilSummary struct {
	Slug             string
	Name             string
	MotionsWithVotes int64
	Fracties         int64
	LastVote         *time.Time
}

// ListCouncils returns the councils of a kind with at least one voted motion,
// by name. Amendementen are left out of the count: the compass only asks
// moties.
func ListCouncils(ctx context.Context, pool *pgxpool.Pool, kind CouncilKind) ([]CouncilSummary, error) {
	rows, err := pool.Query(ctx, `
		SELECT j.jurisdiction_key, j.name, m.voted, m.last_vote, p.fracties
		FROM jurisdictions j
		CROSS JOIN LATERAL (
			-- Copies of one motion (same title, same day) count once.
			SELECT count(DISTINCT (m.title, (m.proposed_at AT TIME ZONE 'Europe/Amsterdam')::date)) AS voted,
			       max(m.proposed_at) AS last_vote
			FROM motions m
			WHERE m.jurisdiction_key = j.jurisdiction_key
			  AND m.source_deleted = false
			  AND m.kind = 'Motie'
			  AND EXISTS (
			      SELECT 1 FROM votes v
			      WHERE v.motion_key = m.motion_key
			        AND v.source_deleted = false
			        AND v.mistake = false
			  )
		) m
		CROSS JOIN LATERAL (
			SELECT count(*) AS fracties
			FROM parties p
			WHERE p.jurisdiction_key = j.jurisdiction_key
			  AND p.source_deleted = false
			  AND p.appointed = false
			  AND p.active_to IS NULL
			  AND p.active_from IS NOT NULL
		) p
		WHERE j.kind = $1
		  AND m.voted > 0
		ORDER BY j.name
	`, kind.Kind)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CouncilSummary, error) {
		var council CouncilSummary
		var key string
		err := row.Scan(&key, &council.Name, &council.MotionsWithVotes, &council.LastVote, &council.Fracties)
		council.Slug = strings.TrimPrefix(key, kind.KeyPrefix)
		return council, err
	})
}

type councilParty struct {
	from  time.Time
	seats int
}

func LoadCouncil(ctx context.Context, pool *pgxpool.Pool, jurisdiction string) (Council, error) {
	council := Council{JurisdictionKey: jurisdiction}
	var kind string
	err := pool.QueryRow(ctx, `
		SELECT kind, name FROM jurisdictions WHERE jurisdiction_key = $1
	`, jurisdiction).Scan(&kind, &council.Name)
	if err != nil {
		return council, err
	}
	var ok bool
	if council.Kind, ok = councilKindOf(kind); !ok {
		return council, pgx.ErrNoRows
	}
	if !council.Kind.TermStart.IsZero() {
		since := council.Kind.TermStart
		council.Since = &since
		return council, nil
	}

	rows, err := pool.Query(ctx, `
		SELECT active_from, COALESCE(seats, 0)
		FROM parties
		WHERE jurisdiction_key = $1 AND source_deleted = false
		  AND active_to IS NULL AND active_from IS NOT NULL
	`, jurisdiction)
	if err != nil {
		return council, err
	}
	parties, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (councilParty, error) {
		var party councilParty
		err := row.Scan(&party.from, &party.seats)
		party.from = politics.Midnight(party.from)
		return party, err
	})
	if err != nil {
		return council, err
	}
	council.Since = councilSince(parties)
	return council, nil
}

func councilSince(parties []councilParty) *time.Time {
	if len(parties) == 0 {
		return nil
	}
	sort.Slice(parties, func(i, j int) bool { return parties[i].from.Before(parties[j].from) })
	total := 0
	for _, party := range parties {
		total += party.seats
	}
	covered := 0
	for _, party := range parties {
		covered += party.seats
		if float64(covered) >= councilSeatShare*float64(total) {
			return &party.from
		}
	}
	return &parties[len(parties)-1].from
}
