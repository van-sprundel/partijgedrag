package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"partijgedrag/internal/analysis"
	"partijgedrag/internal/cache"
)

func TestNewParsesTemplates(t *testing.T) {
	server, err := New(nil, false)
	if err != nil {
		t.Fatalf("New() returned error: %v", err)
	}

	for _, name := range []string{"home", "motions", "motion", "party_likeness", "party_comparison", "party_focus", "coalition_analysis", "coalition_motions", "voting_compass", "compass_results", "councils", "data_quality"} {
		if server.templates[name] == nil {
			t.Fatalf("template %q was not parsed", name)
		}
	}
}

func TestPartyComparisonURL(t *testing.T) {
	got := partyComparisonURL("rutte-iv", 10, "vvd-id", "nsc-id", "disagree", "", 25, 0)
	want := "/partijgelijkenis/vergelijk?party1=vvd-id&party2=nsc-id&period=rutte-iv"
	if got != want {
		t.Fatalf("partyComparisonURL() = %q, want %q", got, want)
	}

	got = partyComparisonURL("rutte-iv", 25, "vvd-id", "nsc-id", "agree", "zorg-en-gezondheid", 50, 50)
	want = "/partijgelijkenis/vergelijk?category=zorg-en-gezondheid&limit=50&minCommon=25&offset=50&party1=vvd-id&party2=nsc-id&period=rutte-iv&relation=agree"
	if got != want {
		t.Fatalf("partyComparisonURL() = %q, want %q", got, want)
	}
}

func TestCompareURLSkipsCellsWithoutData(t *testing.T) {
	matrix := likenessMatrix([]analysis.PartyLikeness{{
		Party1SourceID: "vvd-id",
		Party1Name:     "VVD",
		Party2SourceID: "nsc-id",
		Party2Name:     "NSC",
		CommonMotions:  120,
		SameVotes:      94,
		Similarity:     78.33,
	}})

	if got := compareURL(matrix, "vvd-id", "vvd-id", "rutte-iv", 10); got != "" {
		t.Fatalf("diagonal cell should not link, got %q", got)
	}
	if got := compareURL(matrix, "vvd-id", "unknown-id", "rutte-iv", 10); got != "" {
		t.Fatalf("cell below minCommon should not link, got %q", got)
	}
	// The matrix is mirrored, so a pair links from either side.
	for _, pair := range [][2]string{{"vvd-id", "nsc-id"}, {"nsc-id", "vvd-id"}} {
		if got := compareURL(matrix, pair[0], pair[1], "rutte-iv", 10); got == "" {
			t.Fatalf("cell %v should link to the comparison page", pair)
		}
	}
}

func TestComparisonRelationViewsFollowCategoryFilter(t *testing.T) {
	comparison := analysis.PartyComparison{
		CommonMotions:  100,
		SameVotes:      78,
		DifferentVotes: 22,
		Categories: []analysis.ComparisonCategory{{
			CategoryKey:    "migratie",
			Name:           "Migratie",
			CommonMotions:  30,
			SameVotes:      18,
			DifferentVotes: 12,
		}},
	}
	link := func(relation string, category string, offset int) string { return relation }

	views := comparisonRelationViews(comparison, "", "disagree", link)
	if views[0].Count != 22 || views[1].Count != 78 || views[2].Count != 100 {
		t.Fatalf("unfiltered counts = %d/%d/%d, want 22/78/100", views[0].Count, views[1].Count, views[2].Count)
	}
	if !views[0].Selected || views[1].Selected {
		t.Fatal("expected only the disagree toggle to be selected")
	}

	views = comparisonRelationViews(comparison, "migratie", "agree", link)
	if views[0].Count != 12 || views[1].Count != 18 || views[2].Count != 30 {
		t.Fatalf("filtered counts = %d/%d/%d, want 12/18/30", views[0].Count, views[1].Count, views[2].Count)
	}
	if !views[1].Selected {
		t.Fatal("expected the agree toggle to be selected")
	}
}

func TestComparisonRelationViewsHandleUnknownCategory(t *testing.T) {
	views := comparisonRelationViews(analysis.PartyComparison{CommonMotions: 100, SameVotes: 78, DifferentVotes: 22}, "geen-categorie", "disagree", func(string, string, int) string { return "" })
	for _, view := range views {
		if view.Count != 0 {
			t.Fatalf("unknown category should count nothing, got %s = %d", view.Key, view.Count)
		}
	}
}

func TestMotionsURL(t *testing.T) {
	got := motionsURL("zorg wonen", true, "zorg-en-gezondheid", 50, 100)
	want := "/moties?category=zorg-en-gezondheid&limit=50&offset=100&search=zorg+wonen&withVotes=true"
	if got != want {
		t.Fatalf("motionsURL() = %q, want %q", got, want)
	}
}

func TestCoalitionMotionsURL(t *testing.T) {
	got := coalitionMotionsURL("rutte-iv", "party-id", "ChristenUnie", "against", 25, 50, "10")
	want := "/coalitie/moties?limit=25&minCommon=10&offset=50&partyName=ChristenUnie&partySourceId=party-id&period=rutte-iv&relation=against"
	if got != want {
		t.Fatalf("coalitionMotionsURL() = %q, want %q", got, want)
	}
}

func TestStaticCacheControl(t *testing.T) {
	server, err := New(nil, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	mux := http.NewServeMux()
	server.Register(mux)

	req := httptest.NewRequest("GET", "/static/styles.css", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	got := rec.Header().Get("Cache-Control")
	want := "public, max-age=31536000, immutable"
	if got != want {
		t.Fatalf("expected Cache-Control %q for static files, got %q", want, got)
	}
}

func TestStaticURLVersionsEmbeddedFiles(t *testing.T) {
	versioned := staticURL(false)("styles.css")
	if !strings.HasPrefix(versioned, "/static/styles.css?v=") || len(versioned) == len("/static/styles.css?v=") {
		t.Fatalf("expected a content-hashed URL, got %q", versioned)
	}
	if got := staticURL(true)("styles.css"); got != "/static/styles.css" {
		t.Fatalf("expected a plain URL in dev, got %q", got)
	}
	if got := staticURL(false)("missing.js"); got != "/static/missing.js" {
		t.Fatalf("expected a plain URL for unknown files, got %q", got)
	}
}

func TestDevPagesAreNotCached(t *testing.T) {
	server := Server{dev: true}
	handler := server.cached(cache.PolicyDynamic, func(w http.ResponseWriter, r *http.Request) {})
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest("GET", "/", nil))
	if got := rec.Header().Get("Cache-Control"); got != "no-store, no-cache" {
		t.Fatalf("expected dev pages to be uncached, got %q", got)
	}
}

func TestStellingValue(t *testing.T) {
	subject := "Gewijzigde motie van het lid Van der Plas over zones beperken tot maximaal 250 meter (t.v.v. 35334-457)"
	title := "Stikstofbeleid"
	cases := []struct {
		values []any
		want   string
	}{
		{[]any{&subject, &title}, "Zones beperken tot maximaal 250 meter"},
		{[]any{"Motie van de leden Dijk en Drost over het eigen risico niet verhogen "}, "Het eigen risico niet verhogen"},
		{[]any{"Nader gewijzigde motie van het lid Klink c.s. over één loket"}, "Één loket"},
		{[]any{(*string)(nil), &title}, "Stikstofbeleid"},
		{[]any{(*string)(nil)}, ""},
	}
	for _, testCase := range cases {
		if got := stellingValue(testCase.values...); got != testCase.want {
			t.Errorf("stellingValue(%v) = %q, want %q", testCase.values, got, testCase.want)
		}
	}
}

func TestSharePreviewMeta(t *testing.T) {
	server, err := New(nil, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	render := func(name string, data any) string {
		var buffer strings.Builder
		if err := server.templates[name].ExecuteTemplate(&buffer, "base", data); err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		return buffer.String()
	}
	expect := func(html string, want ...string) {
		t.Helper()
		for _, tag := range want {
			if !strings.Contains(html, tag) {
				t.Errorf("missing %s", tag)
			}
		}
	}

	subject := "Motie van het lid Dijk over het eigen risico & de zorg"
	status := "Aangenomen"
	html := render("motion", motionPage{Motion: analysis.Motion{Subject: &subject, Status: &status, VoteCount: 150, VotesFor: 88, VotesAgainst: 62}})
	expect(html,
		`<meta property="og:title" content="Motie van het lid Dijk over het eigen risico &amp; de zorg">`,
		`<meta property="og:description" content="Aangenomen · 88 voor, 62 tegen">`,
	)

	html = render("motion", motionPage{Motion: analysis.Motion{Subject: &subject}})
	expect(html, `<meta property="og:description" content="geen stemgegevens">`)

	html = render("compass_results", compassResultsPage{Results: analysis.CompassResults{
		Session: analysis.CompassSession{Answers: make([]analysis.CompassAnswer, 24)},
		Matches: []analysis.CompassMatch{
			{PartyName: "D66", Match: 82.4},
			{PartyName: "GL-PvdA", Match: 78},
			{PartyName: "Volt", Match: 75},
			{PartyName: "CDA", Match: 60},
		},
	}})
	expect(html,
		`<meta property="og:title" content="Stemwijzer: D66 past het best (82%)">`,
		`<meta property="og:description" content="D66 82%, GL-PvdA 78%, Volt 75% · 24 stellingen beantwoord">`,
	)

	html = render("about", nil)
	expect(html,
		`<meta property="og:title" content="Over - Partijgedrag">`,
		`<meta property="og:description" content="Stemgedrag van politieke partijen in de Tweede Kamer,`,
	)
}

func TestOfficialTextURL(t *testing.T) {
	xml := "https://zoek.officielebekendmakingen.nl/kst-36045-299.xml"
	pdf := "https://repository.officiele-overheidspublicaties.nl/x.pdf"
	cases := []struct {
		value *string
		want  string
	}{
		{&xml, "https://zoek.officielebekendmakingen.nl/kst-36045-299.html"},
		{&pdf, pdf},
		{nil, ""},
	}
	for _, testCase := range cases {
		if got := officialTextURL(testCase.value); got != testCase.want {
			t.Errorf("officialTextURL(%v) = %q, want %q", testCase.value, got, testCase.want)
		}
	}
}

func TestMotionPageShowsText(t *testing.T) {
	server, err := New(nil, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	render := func(data motionPage) string {
		var buffer strings.Builder
		if err := server.templates["motion"].ExecuteTemplate(&buffer, "base", data); err != nil {
			t.Fatalf("render motion: %v", err)
		}
		return buffer.String()
	}

	documentURL := "https://zoek.officielebekendmakingen.nl/kst-36045-299.xml"
	html := render(motionPage{Motion: analysis.Motion{
		BulletPoints: []string{"Constaterende dat de wachttijden oplopen", "Verzoekt de regering om actie te ondernemen"},
		DocumentURL:  &documentURL,
	}})
	for _, want := range []string{
		"<h2>Tekst van de motie</h2>",
		"<summary>Overwegingen</summary>",
		"<li>Constaterende dat de wachttijden oplopen</li>",
		"<li>Verzoekt de regering om actie te ondernemen</li>",
		`href="https://zoek.officielebekendmakingen.nl/kst-36045-299.html"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s", want)
		}
	}

	if html := render(motionPage{Motion: analysis.Motion{}}); strings.Contains(html, "Tekst van de motie") {
		t.Error("motion without text or document url still renders the text section")
	}
}

func TestSplitDictum(t *testing.T) {
	bullets := []string{"Constaterende dat A", "Overwegende dat B", "Verzoekt de regering C", "Spreekt uit dat D", "Keurt het voorstel af"}
	got := splitDictum(bullets)
	if strings.Join(got.Asks, "|") != "Verzoekt de regering C|Spreekt uit dat D|Keurt het voorstel af" {
		t.Errorf("asks = %q", got.Asks)
	}
	if strings.Join(got.Reasons, "|") != "Constaterende dat A|Overwegende dat B" {
		t.Errorf("reasons = %q", got.Reasons)
	}
	listed := splitDictum([]string{"overwegende dat A", "verzoekt de regering:", "- B te doen;", "- C te laten"})
	if strings.Join(listed.Asks, "|") != "verzoekt de regering:|- B te doen;|- C te laten" {
		t.Errorf("items after the request belong to it, asks = %q", listed.Asks)
	}
	plain := splitDictum([]string{"Constaterende dat A"})
	if len(plain.Asks) != 1 || plain.Reasons != nil {
		t.Errorf("without a request every bullet stays visible, got %+v", plain)
	}
}
