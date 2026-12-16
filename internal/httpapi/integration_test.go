package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/analysis"
	"partijgedrag/internal/cache"
	"partijgedrag/internal/migrate"
)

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
	schema := fmt.Sprintf("partijgedrag_test_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err = pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cache.Global().Invalidate()
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if err = migrate.Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sql, err := os.ReadFile("testdata/votes.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestVotingData(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	period, err := analysis.LoadCabinetPeriod(ctx, pool, "nl-tweede-kamer", "jetten-i")
	if err != nil {
		t.Fatal(err)
	}
	if got := period.StartedOn.UTC().Format(time.RFC3339); got != "2026-02-22T23:00:00Z" {
		t.Fatal(got)
	}
	coalition, err := analysis.LoadCoalitionAnalysis(ctx, pool, analysis.CoalitionAnalysisOptions{Period: period, MinCommon: 1})
	if err != nil {
		t.Fatal(err)
	}
	if s := coalition.Summary; s.MotionsWithCoalitionVotes != 3 || s.Unanimous() != 1 || s.Split != 2 || s.ClearBlocPosition != 2 {
		t.Errorf("unexpected coalition counts %+v", s)
	}
	old, err := analysis.LoadCabinetPeriod(ctx, pool, "nl-tweede-kamer", "schoof-i")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []analysis.CabinetPeriod{old, period} {
		common, same := 3, 1
		if p.PeriodKey == old.PeriodKey {
			common, same = 1, 0
		}
		options := analysis.PartyComparisonOptions{Party1SourceID: "D66", Party2SourceID: "VVD", DateFrom: &p.StartedOn, DateTo: p.EndedOn}
		pair, err := analysis.LoadPartyComparison(ctx, pool, options)
		if err != nil || pair.CommonMotions != common || pair.SameVotes != same {
			t.Fatalf("%s pair %+v, %v", p.Name, pair, err)
		}
		focus, err := analysis.LoadPartyFocus(ctx, pool, analysis.PartyFocusOptions{PartySourceID: "D66", DateFrom: &p.StartedOn, DateTo: p.EndedOn, MinCommon: 1})
		if err != nil || focus.Totals.MotionsVoted != common {
			t.Fatalf("%s focus %+v, %v", p.Name, focus, err)
		}
		matrix, err := analysis.LoadPartyLikeness(ctx, pool, analysis.PartyLikenessOptions{DateFrom: &p.StartedOn, DateTo: p.EndedOn, MinCommon: 1})
		if err != nil {
			t.Fatal(err)
		}
		for _, rows := range [][]analysis.PartyLikeness{matrix, focus.Likeness} {
			found := false
			for _, row := range rows {
				if row.Party1SourceID == "D66" && row.Party2SourceID == "VVD" {
					found = row.CommonMotions == common && row.SameVotes == same
				}
			}
			if !found {
				t.Errorf("%s unexpected likeness %+v", p.Name, rows)
			}
		}
	}
	motions, err := analysis.LoadVotingCompassMotions(ctx, pool, analysis.VotingCompassOptions{MinParties: 2, PartySourceIDs: []string{"D66", "VVD"}, DateFrom: &period.StartedOn})
	if err != nil || len(motions) != 2 || motions[0].MotionKey != "tied" || motions[1].MotionKey != "split" {
		t.Fatalf("party filter %+v, %v", motions, err)
	}
	answers := []analysis.CompassAnswer{{MotionKey: "same", Answer: "FOR"}, {MotionKey: "tied", Answer: "AGAINST"}}
	key, err := analysis.SaveCompassSession(ctx, pool, "", answers, 2)
	if err != nil {
		t.Fatal(err)
	}
	session, err := analysis.LoadCompassSession(ctx, pool, key)
	if err != nil {
		t.Fatal(err)
	}
	results, err := analysis.ScoreCompassSession(ctx, pool, session)
	if err != nil || len(results.Matches) != 2 || results.Matches[0].PartyName != "VVD" || results.Matches[0].Match != 100 || results.Matches[1].Match != 50 || len(results.Inconclusive) != 1 || results.Inconclusive[0].PartyName != "CDA" {
		t.Fatalf("scores %+v, %v", results, err)
	}
	handler := Server{Pool: pool}.Handler()
	t.Run("external sync", func(t *testing.T) {
		c := cache.New()
		c.Set("fixture", 1)
		for _, changed := range []int{0, 1} {
			_, err := pool.Exec(ctx, `INSERT INTO ingestion_runs(source_key,pipeline,status,records_changed,finished_at)
				VALUES ('tweedekamer-odata-v2','test','succeeded',$1,now())`, changed)
			if err != nil {
				t.Fatal(err)
			}
			if err = c.Refresh(ctx, pool); err != nil {
				t.Fatal(err)
			}
			if _, ok := c.Get("fixture"); ok != (changed == 0) {
				t.Fatalf("cached=%v after records_changed=%d", ok, changed)
			}
		}
		c.Set("fixture", 2)
		if err := c.Refresh(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if _, ok := c.Get("fixture"); !ok {
			t.Fatal("evicted twice for one sync")
		}
	})
	for path, want := range map[string][]string{
		"/":                                  {`href="/partijgelijkenis"`, "Hoe stemt mijn partij per onderwerp?", "Hoe eensgezind is de coalitie?"},
		"/stemwijzer?limit=20":               {"Iedereen met de link", fmt.Sprintf("MAX_ANSWERS: %d", analysis.MaxCompassAnswers)},
		"/api/motions/split":                 {`"status":"Vrijgegeven"`, `"outcome":"Aangenomen"`, `"votesFor":2`},
		"/api/motions/local/party-positions": {`"partyName":"Fractie PvdL"`, `"votesFor":3`, `"totalVotes":3`},
		"/api/motions/local":                 {`"categoryKey":"provincie-wonen"`},
		"/api/ingestion-runs?failed=true":    {`"runs":[]`},
		"/api/party-likeness?period=custom&dateFrom=2026-07-01&dateTo=2026-07-01&minCommon=1":      {`"commonMotions":1`},
		"/api/coalition-analysis?minCommon=1":                                                      {`"unanimous":1`, `"clearBlocPosition":2`},
		"/api/party-likeness?jurisdiction=nl-provincie-limburg&period=custom&minCommon=1":          {`"GroenLinks Limburg"`, `"PvdL"`},
		"/api/party-focus?jurisdiction=nl-provincie-limburg&period=custom&party=obv-1&minCommon=1": {`"GroenLinks Limburg"`},
		"/api/compass-sessions/" + key:                                                             {"VVD"},
		"/moties?search=21501-32-1866":                                                             {"2026-02-23", "Aangenomen", "/moties/split"},
		"/api/motions?search=21501-32-1866":                                                        {`"motionKey":"split"`},
		"/moties/same":                                                                             {"2026-07-01", "Aangenomen"},
		"/moties/local":                                                                            {`href="/provincie/limburg/moties"`, `href="/provincie/limburg/moties?category=provincie-wonen"`},
		"/provincie/limburg/moties?category=provincie-wonen":                                       {"/moties/local"},
		"/coalitie?minCommon=1":                                                                    {"Eensgezinde coalitie</dt><dd>1"},
		"/stemwijzer/resultaat/" + key:                                                             {"100%", "50%"},
		"/stemwijzer/instellingen":                                                                 {"Stemwijzer", "D66"},
		"/partijgelijkenis?minCommon=1":                                                            {"D66", "VVD"},
		"/partijfocus?party=D66":                                                                   {"Landbouw"},
	} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != 200 {
				t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
			}
			if strings.HasSuffix(path, key) && !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
				t.Error("saved answers are cacheable")
			}
			for _, needle := range want {
				if !strings.Contains(strings.Join(strings.Fields(rec.Body.String()), " "), needle) {
					t.Errorf("missing %s", needle)
				}
			}
		})
	}
}
