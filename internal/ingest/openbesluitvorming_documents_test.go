package ingest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/source/openbesluitvorming"
)

func seedOBVSource(t *testing.T, pool *pgxpool.Pool, obvKey, jurisdictionKey string) obvSource {
	t.Helper()
	ctx := t.Context()
	sourceKey := OpenBesluitvormingSourceKey(obvKey)
	if _, err := pool.Exec(ctx, `
		INSERT INTO jurisdictions (jurisdiction_key, kind, name, country_code)
		VALUES ($1, 'municipality', 'Teststad', 'NL')
		ON CONFLICT (jurisdiction_key) DO NOTHING
	`, jurisdictionKey); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO data_sources (source_key, jurisdiction_key, provider, name, base_url, enabled)
		VALUES ($1, $2, 'openbesluitvorming', 'Open Besluitvorming Teststad', 'https://openbesluitvorming.nl', true)
		ON CONFLICT (source_key) DO NOTHING
	`, sourceKey, jurisdictionKey); err != nil {
		t.Fatal(err)
	}
	return obvSource{
		OBVKey:          obvKey,
		SourceKey:       sourceKey,
		JurisdictionKey: jurisdictionKey,
		Kind:            "municipality",
		Label:           "Teststad",
	}
}

func seedOBVMotion(t *testing.T, pool *pgxpool.Pool, source obvSource, sourceID string, proposedAt, sourceUpdatedAt time.Time, withVotes bool) string {
	t.Helper()
	ctx := t.Context()
	motionKey := obvMotionKey(source, sourceID)
	rawPayload := `{"type":"Motion","name":"Testmotie","motion_type":"Moties","attachment":["document:test:1"]}`
	if _, err := pool.Exec(ctx, `
		INSERT INTO raw_records (source_key, collection, source_id, source_updated_at, source_deleted, payload, payload_hash)
		VALUES ($1, $2, $3, $4, false, $5::jsonb, $6)
	`, source.SourceKey, obvMotionCollection, sourceID, sourceUpdatedAt, rawPayload, hashBytes([]byte(rawPayload))); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO motions (
			motion_key, source_key, jurisdiction_key, source_id,
			title, kind, proposed_at, source_updated_at, source_deleted, raw_collection, votes_synced_at
		)
		VALUES ($1, $2, $3, $4, 'Testmotie', 'Motie', $5, $6, false, $7, now())
	`, motionKey, source.SourceKey, source.JurisdictionKey, sourceID, proposedAt, sourceUpdatedAt, obvMotionCollection); err != nil {
		t.Fatal(err)
	}
	decisionKey := source.SourceKey + ":decision:" + sourceID
	if _, err := pool.Exec(ctx, `
		INSERT INTO decisions (decision_key, source_key, motion_key, source_id, decision_order, source_deleted)
		VALUES ($1, $2, $3, $4, 1, false)
	`, decisionKey, source.SourceKey, motionKey, sourceID+"#decision"); err != nil {
		t.Fatal(err)
	}
	if withVotes {
		if _, err := pool.Exec(ctx, `
			INSERT INTO votes (
				vote_key, source_key, motion_key, decision_key, source_id,
				vote_type, party_source_id, party_name, person_source_id, mistake, source_deleted
			)
			VALUES ($1, $2, $3, $4, $5, 'Voor', 'party:d66', 'D66', 'person:1', false, false)
		`, source.SourceKey+":vote:"+sourceID+"#1", source.SourceKey, motionKey, decisionKey, sourceID+"#1"); err != nil {
			t.Fatal(err)
		}
	}
	return motionKey
}

func TestOBVMotionDocumentsRetriesLaggingEntities(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	source := seedOBVSource(t, pool, "teststad", "nl-gemeente-teststad")

	now := time.Now().UTC()
	recentID := "motion:test:recent"
	oldReupdatedID := "motion:test:old-reupdated"
	ancientID := "motion:test:ancient"
	unparseableID := "motion:test:unparseable"

	recentKey := seedOBVMotion(t, pool, source, recentID, now.Add(-24*time.Hour), now.Add(-time.Hour), true)
	oldReupdatedKey := seedOBVMotion(t, pool, source, oldReupdatedID, now.Add(-200*24*time.Hour), now.Add(-2*time.Hour), true)
	ancientKey := seedOBVMotion(t, pool, source, ancientID, now.Add(-200*24*time.Hour), now.Add(-180*24*time.Hour), true)
	unparseableKey := seedOBVMotion(t, pool, source, unparseableID, now.Add(-24*time.Hour), now.Add(-time.Hour), true)
	unvotedID := "motion:test:unvoted"
	unvotedKey := seedOBVMotion(t, pool, source, unvotedID, now.Add(-12*time.Hour), now.Add(-time.Hour), false)

	validText := "Constaterende dat er water stroomt;\nVerzoekt het college de dijk te versterken.\nEn gaat over tot de orde van de dag."
	type mockResp struct {
		status int
		entity openbesluitvorming.Entity
	}
	responses := map[string]mockResp{
		recentID:       {status: http.StatusNotFound},
		oldReupdatedID: {status: http.StatusOK, entity: openbesluitvorming.Entity{EntityID: oldReupdatedID}},
		ancientID:      {status: http.StatusNotFound},
		unparseableID: {status: http.StatusOK, entity: openbesluitvorming.Entity{
			EntityID:     unparseableID,
			MarkdownText: "Alleen een scan zonder motiekoppen.",
			PDFURL:       "https://example.org/scan.pdf",
		}},
		unvotedID: {status: http.StatusOK, entity: openbesluitvorming.Entity{
			EntityID:     unvotedID,
			MarkdownText: validText,
			PDFURL:       "https://example.org/unvoted.pdf",
		}},
	}
	hits := map[string]int{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/entities/")
		hits[id]++
		resp, ok := responses[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if resp.status != http.StatusOK {
			w.WriteHeader(resp.status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp.entity)
	}))
	defer server.Close()

	job := OpenBesluitvormingMotionDocumentsIngest{
		Pool:          pool,
		Client:        openbesluitvorming.NewClient(server.URL),
		Source:        source.OBVKey,
		Limit:         100,
		ResyncGrace:   90 * 24 * time.Hour,
		RetryCooldown: 6 * time.Hour,
	}

	// Pass 1: all five motions (including the unvoted one) are unsynced, so all are attempted.
	if err := job.Run(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{recentID, oldReupdatedID, ancientID, unparseableID, unvotedID} {
		if hits[id] != 1 {
			t.Fatalf("pass 1 hits[%s] = %d, want 1", id, hits[id])
		}
	}
	var unvotedCount int
	if err := pool.QueryRow(ctx, `SELECT jsonb_array_length(bullet_points) FROM motions WHERE motion_key = $1`, unvotedKey).Scan(&unvotedCount); err != nil || unvotedCount != 2 {
		t.Fatalf("unvoted motion bullets = %d, err=%v", unvotedCount, err)
	}

	// Simulate categorize having run before text arrived.
	if _, err := pool.Exec(ctx, `UPDATE motions SET categorized_at = now() WHERE motion_key = $1`, recentKey); err != nil {
		t.Fatal(err)
	}

	// Pass 2 immediately after: RetryCooldown prevents polling any of them yet.
	if err := job.Run(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{recentID, oldReupdatedID, ancientID, unparseableID} {
		if hits[id] != 1 {
			t.Fatalf("pass 2 (within cooldown) hits[%s] = %d, want 1", id, hits[id])
		}
	}

	// Age document_synced_at past cooldown, and make OBV return full text now.
	if _, err := pool.Exec(ctx, `UPDATE motions SET document_synced_at = now() - interval '7 hours'`); err != nil {
		t.Fatal(err)
	}
	responses[recentID] = mockResp{status: http.StatusOK, entity: openbesluitvorming.Entity{
		EntityID:     recentID,
		MarkdownText: validText,
		PDFURL:       "https://example.org/recent.pdf",
	}}
	responses[oldReupdatedID] = mockResp{status: http.StatusOK, entity: openbesluitvorming.Entity{
		EntityID:     oldReupdatedID,
		MarkdownText: validText,
		PDFURL:       "https://example.org/old-reupdated.pdf",
	}}
	responses[ancientID] = mockResp{status: http.StatusOK, entity: openbesluitvorming.Entity{
		EntityID:     ancientID,
		MarkdownText: validText,
		PDFURL:       "https://example.org/ancient.pdf",
	}}

	// Pass 3: recent and old-reupdated are retried and populated; ancient (past grace)
	// and unparseable (already has non-empty markdownText stored) are skipped.
	if err := job.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if hits[recentID] != 2 || hits[oldReupdatedID] != 2 {
		t.Fatalf("expected retries for recent (%d) and old-reupdated (%d)", hits[recentID], hits[oldReupdatedID])
	}
	if hits[ancientID] != 1 {
		t.Fatalf("ancient motion past grace should not be retried, hits=%d", hits[ancientID])
	}
	if hits[unparseableID] != 1 {
		t.Fatalf("motion with stored markdownText should not be refetched, hits=%d", hits[unparseableID])
	}

	// Verify recent got bullets, document_url, and had categorized_at cleared.
	var bullets []string
	var docURL *string
	var categorizedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT bullet_points, document_url, categorized_at FROM motions WHERE motion_key = $1`, recentKey).
		Scan(&bullets, &docURL, &categorizedAt); err != nil {
		t.Fatal(err)
	}
	if len(bullets) != 2 {
		t.Fatalf("recent bullets = %#v, want 2", bullets)
	}
	if docURL == nil || *docURL != "https://example.org/recent.pdf" {
		t.Fatalf("recent document_url = %v", docURL)
	}
	if categorizedAt != nil {
		t.Fatalf("expected categorized_at to be cleared when bullets arrive, got %v", categorizedAt)
	}

	// Verify oldReupdated also got bullets, while ancient stayed empty and unparseable kept its pdfUrl.
	var oldCount int
	if err := pool.QueryRow(ctx, `SELECT jsonb_array_length(bullet_points) FROM motions WHERE motion_key = $1`, oldReupdatedKey).Scan(&oldCount); err != nil || oldCount != 2 {
		t.Fatalf("oldReupdated bullets = %d, err=%v", oldCount, err)
	}
	var ancientDocURL *string
	if err := pool.QueryRow(ctx, `SELECT document_url FROM motions WHERE motion_key = $1`, ancientKey).Scan(&ancientDocURL); err != nil || ancientDocURL != nil {
		t.Fatalf("ancient document_url = %v, err=%v", ancientDocURL, err)
	}
	var unparseableURL *string
	if err := pool.QueryRow(ctx, `SELECT document_url FROM motions WHERE motion_key = $1`, unparseableKey).Scan(&unparseableURL); err != nil || unparseableURL == nil || *unparseableURL != "https://example.org/scan.pdf" {
		t.Fatalf("unparseable document_url = %v, err=%v", unparseableURL, err)
	}

	// Pass 4 after aging again: none should be retried now.
	if _, err := pool.Exec(ctx, `UPDATE motions SET document_synced_at = now() - interval '7 hours'`); err != nil {
		t.Fatal(err)
	}
	if err := job.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if hits[recentID] != 2 || hits[oldReupdatedID] != 2 {
		t.Fatalf("completed motions should not be retried: recent=%d oldReupdated=%d", hits[recentID], hits[oldReupdatedID])
	}
}

func TestOBVStoreMotionResetsDocumentSyncedAtOnlyWhenBlankAndChanged(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	source := seedOBVSource(t, pool, "teststad", "nl-gemeente-teststad")
	now := time.Now().UTC()

	blankID := "motion:test:blank"
	filledID := "motion:test:filled"
	blankKey := seedOBVMotion(t, pool, source, blankID, now, now, true)
	filledKey := seedOBVMotion(t, pool, source, filledID, now, now, true)

	if _, err := pool.Exec(ctx, `UPDATE motions SET document_synced_at = now() WHERE motion_key = $1`, blankKey); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE motions SET document_synced_at = now(), bullet_points = '["Verzoekt het college actie."]'::jsonb WHERE motion_key = $1`, filledKey); err != nil {
		t.Fatal(err)
	}

	ingest := OpenBesluitvormingMotionIngest{Pool: pool}
	updatedPayload := json.RawMessage(`{"type":"Motion","name":"Testmotie (gewijzigd)","motion_type":"Moties","attachment":["document:test:2"]}`)

	for _, id := range []string{blankID, filledID} {
		changed, err := ingest.storeMotion(ctx, source, openbesluitvorming.ExportRecord{
			EntityID:    id,
			EntityType:  obvMotionCollection,
			Time:        &now,
			ContentHash: "sha256:new-hash",
			Payload:     updatedPayload,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			t.Fatalf("expected rawChanged=true for %s", id)
		}
	}

	var blankSynced, filledSynced *time.Time
	if err := pool.QueryRow(ctx, `SELECT document_synced_at FROM motions WHERE motion_key = $1`, blankKey).Scan(&blankSynced); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT document_synced_at FROM motions WHERE motion_key = $1`, filledKey).Scan(&filledSynced); err != nil {
		t.Fatal(err)
	}
	if blankSynced != nil {
		t.Fatalf("expected blank motion document_synced_at to be cleared on change, got %v", blankSynced)
	}
	if filledSynced == nil {
		t.Fatal("expected filled motion to keep document_synced_at on change")
	}
}
