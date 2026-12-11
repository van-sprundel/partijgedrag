package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/analysis"
	"partijgedrag/internal/cache"
	"partijgedrag/internal/categorize"
	"partijgedrag/internal/politics"
	"partijgedrag/internal/status"
)

//go:embed templates/*.html static
var embedded embed.FS

// diskRoot is where this package's templates and static files live on disk,
// relative to the repo root. Dev mode serves from here instead of the
// embedded copies, so edits show up on browser refresh without a rebuild.
const diskRoot = "internal/web"

var staticVersions = func() map[string]string {
	versions := make(map[string]string)
	_ = fs.WalkDir(embedded, "static", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := fs.ReadFile(embedded, path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		versions[strings.TrimPrefix(path, "static/")] = hex.EncodeToString(sum[:6])
		return nil
	})
	return versions
}()

func staticURL(dev bool) func(string) string {
	return func(name string) string {
		if version, ok := staticVersions[name]; ok && !dev {
			return "/static/" + name + "?v=" + version
		}
		return "/static/" + name
	}
}

type Server struct {
	Pool      *pgxpool.Pool
	templates map[string]*template.Template
	dev       bool
}

func MustNew(pool *pgxpool.Pool, dev bool) Server {
	server, err := New(pool, dev)
	if err != nil {
		panic(err)
	}
	return server
}

func New(pool *pgxpool.Pool, dev bool) (Server, error) {
	source := fs.FS(embedded)
	if dev {
		if _, err := os.Stat(diskRoot + "/templates"); err != nil {
			return Server{}, fmt.Errorf("dev mode serves templates from ./%s, run from the repo root: %w", diskRoot, err)
		}
		source = os.DirFS(diskRoot)
	}

	templates := make(map[string]*template.Template)
	for _, name := range []string{"home", "about", "motions", "motion", "party_likeness", "party_comparison", "party_focus", "coalition_analysis", "coalition_motions", "voting_compass", "voting_compass_settings", "compass_results", "councils", "data_quality"} {
		parsed, err := parseTemplate(source, name, dev)
		if err != nil {
			return Server{}, err
		}
		templates[name] = parsed
	}

	return Server{
		Pool:      pool,
		templates: templates,
		dev:       dev,
	}, nil
}

func (server Server) Register(mux *http.ServeMux) {
	var staticFS http.Handler
	if server.dev {
		staticFS = http.StripPrefix("/static/", http.FileServer(http.Dir(diskRoot+"/static")))
	} else {
		staticFiles, err := fs.Sub(embedded, "static")
		if err != nil {
			panic(err)
		}
		staticFS = http.StripPrefix("/static/", http.FileServerFS(staticFiles))
	}
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if server.dev {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		staticFS.ServeHTTP(w, r)
	}))

	mux.HandleFunc("GET /robots.txt", serveRobots)
	mux.HandleFunc("GET /", server.cached(cache.PolicyDynamic, server.home))
	mux.HandleFunc("GET /over", server.cached(cache.PolicyDynamic, server.about))
	mux.HandleFunc("GET /partijen/{sourceID}/logo", server.partyLogo)
	mux.HandleFunc("GET /partijgelijkenis", server.cached(cache.PolicyDynamic, Heavy(server.partyLikeness)))
	mux.HandleFunc("GET /partijgelijkenis/vergelijk", server.cached(cache.PolicyDynamic, Heavy(server.partyComparison)))
	mux.HandleFunc("GET /partijfocus", server.cached(cache.PolicyDynamic, Heavy(server.partyFocus)))
	mux.HandleFunc("GET /coalitie", server.cached(cache.PolicyDynamic, Heavy(server.coalitionAnalysis)))
	mux.HandleFunc("GET /coalitie/moties", server.cached(cache.PolicyDynamic, Heavy(server.coalitionMotions)))
	mux.HandleFunc("GET /stemwijzer", server.cached(cache.PolicyDynamic, Heavy(server.votingCompass)))
	mux.HandleFunc("GET /stemwijzer/instellingen", server.cached(cache.PolicyDynamic, server.votingCompassSettings))
	for _, kind := range analysis.CouncilKinds {
		index := "/" + kind.Path
		mux.HandleFunc("GET "+index, server.cached(cache.PolicyDynamic, server.councils(kind)))
		mux.Handle("GET "+index+"/{$}", http.RedirectHandler(index, http.StatusMovedPermanently))
		mux.HandleFunc("GET "+index+"/{council}/moties", server.cached(cache.PolicyDynamic, server.councilMotions(kind)))
		mux.HandleFunc("GET "+index+"/{council}/stemwijzer", server.cached(cache.PolicyDynamic, Heavy(server.councilCompass(kind))))
		mux.HandleFunc("GET "+index+"/{council}/stemwijzer/instellingen", server.cached(cache.PolicyDynamic, server.councilCompassSettings(kind)))
	}
	mux.HandleFunc("GET /stemwijzer/resultaat/{sessionKey}", server.cached(cache.PolicyImmutable, server.compassResults))
	// Internal ingestion diagnostics, including the CLI commands to run against
	// the host. Nothing there is meaningful to a visitor, so it stays in dev.
	if server.dev {
		mux.HandleFunc("GET /datakwaliteit", server.cached(cache.PolicyNoStore, server.dataQuality))
	}
	mux.HandleFunc("GET /moties", server.cached(cache.PolicyDynamic, server.motions))
	mux.HandleFunc("GET /moties/{motionKey}", server.cached(cache.PolicyDynamic, server.motion))

	// The English paths the site used before; shared links and bookmarks
	// still point at them.
	for old, path := range map[string]string{
		"/about":                      "/over",
		"/party-likeness":             "/partijgelijkenis",
		"/party-likeness/compare":     "/partijgelijkenis/vergelijk",
		"/party-focus":                "/partijfocus",
		"/coalition-analysis":         "/coalitie",
		"/coalition-analysis/motions": "/coalitie/moties",
		"/voting-compass":             "/stemwijzer",
		"/voting-compass/settings":    "/stemwijzer/instellingen",
		"/motions":                    "/moties",
	} {
		mux.Handle("GET "+old, movedTo(func(*http.Request) string { return path }))
	}
	mux.Handle("GET /motions/{motionKey}", movedTo(func(request *http.Request) string {
		return "/moties/" + url.PathEscape(request.PathValue("motionKey"))
	}))
	mux.Handle("GET /compass/results/{sessionKey}", movedTo(func(request *http.Request) string {
		return "/stemwijzer/resultaat/" + url.PathEscape(request.PathValue("sessionKey"))
	}))
	mux.Handle("GET /parties/{sourceID}/logo", movedTo(func(request *http.Request) string {
		return "/partijen/" + url.PathEscape(request.PathValue("sourceID")) + "/logo"
	}))
}

// movedTo permanently redirects to the path target returns, keeping the query.
func movedTo(target func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		location := target(request)
		if request.URL.RawQuery != "" {
			location += "?" + request.URL.RawQuery
		}
		http.Redirect(response, request, location, http.StatusMovedPermanently)
	})
}

func (server Server) cached(policy cache.CachePolicy, next http.HandlerFunc) http.HandlerFunc {
	if server.dev {
		policy = cache.PolicyNoStore
	}
	return cache.Global().Middleware(policy, next)
}

func parseTemplate(source fs.FS, name string, dev bool) (*template.Template, error) {
	base, err := fs.ReadFile(source, "templates/base.html")
	if err != nil {
		return nil, err
	}
	page, err := fs.ReadFile(source, "templates/"+name+".html")
	if err != nil {
		return nil, err
	}

	tmpl := template.New(name).Funcs(template.FuncMap{
		"compare":  compareURL,
		"date":     dateValue,
		"dev":      func() bool { return dev },
		"fallback": fallback,
		"likeness": likenessValue,
		"official": officialTextURL,
		"dictum":   splitDictum,
		"percent":  percentValue,
		"positie":  positieLabel,
		"share":    shareValue,
		"static":   staticURL(dev),
		"stelling": stellingValue,
		"tint":     tintStyle,
		"time":     timeValue,
	})
	if _, err := tmpl.Parse(string(base)); err != nil {
		return nil, err
	}
	return tmpl.Parse(string(page))
}

func (server Server) home(response http.ResponseWriter, request *http.Request) {
	if request.URL.Path != "/" {
		http.NotFound(response, request)
		return
	}

	summary, err := status.LoadSiteStats(request.Context(), server.Pool)
	if err != nil {
		writeError(response, err)
		return
	}
	recent, err := loadRecentVotedMotions(request.Context(), server.Pool, "nl-tweede-kamer", 5)
	if err != nil {
		writeError(response, err)
		return
	}

	server.render(response, "home", homePage{
		Summary: summary,
		Recent:  recent,
	})
}

func (server Server) about(response http.ResponseWriter, request *http.Request) {
	summary, err := status.LoadSiteStats(request.Context(), server.Pool)
	if err != nil {
		writeError(response, err)
		return
	}

	var firstMotion, lastMotion *time.Time
	err = server.Pool.QueryRow(request.Context(), `
		SELECT min(proposed_at), max(proposed_at)
		FROM motions
		WHERE jurisdiction_key = 'nl-tweede-kamer'
		  AND source_deleted = false
	`).Scan(&firstMotion, &lastMotion)
	if err != nil {
		writeError(response, err)
		return
	}

	server.render(response, "about", aboutPage{
		Summary:     summary,
		FirstMotion: firstMotion,
		LastMotion:  lastMotion,
	})
}

func (server Server) motions(response http.ResponseWriter, request *http.Request) {
	server.renderMotions(response, request, "nl-tweede-kamer", "/moties", nil, "", "")
}

func (server Server) councilMotions(kind analysis.CouncilKind) http.HandlerFunc {
	return func(response http.ResponseWriter, request *http.Request) {
		council, ok := server.loadCouncil(kind, response, request)
		if !ok {
			return
		}
		basePath := "/" + kind.Path + "/" + council.Slug() + "/moties"
		server.renderMotions(response, request, council.JurisdictionKey, basePath, &council, "/"+kind.Path, councilCopy[kind.Kind].Title)
	}
}

func (server Server) renderMotions(response http.ResponseWriter, request *http.Request, jurisdiction string, basePath string, council *analysis.Council, backURL string, backLabel string) {
	query := request.URL.Query()
	limit := clamp(parseInt(query.Get("limit"), 25), 1, 100)
	offset := max(parseInt(query.Get("offset"), 0), 0)
	search := strings.TrimSpace(query.Get("search"))
	withVotes := query.Get("withVotes") == "true"
	category := query.Get("category")

	categories, err := categorize.LoadCategories(request.Context(), server.Pool, jurisdiction)
	if err != nil {
		writeError(response, err)
		return
	}

	motions, total, err := loadMotions(request.Context(), server.Pool, motionListOptions{
		Jurisdiction: jurisdiction,
		Search:       search,
		WithVotes:    withVotes,
		Category:     category,
		Limit:        limit,
		Offset:       offset,
	})
	if err != nil {
		writeError(response, err)
		return
	}

	page := motionsPage{
		BasePath:   basePath,
		Council:    council,
		BackURL:    backURL,
		BackLabel:  backLabel,
		Motions:    motions,
		Total:      total,
		Limit:      limit,
		Offset:     offset,
		Search:     search,
		WithVotes:  withVotes,
		Category:   category,
		Categories: categories,
	}
	if offset > 0 {
		page.PrevURL = motionsPathURL(basePath, search, withVotes, category, limit, max(offset-limit, 0))
	}
	if offset+limit < total {
		page.NextURL = motionsPathURL(basePath, search, withVotes, category, limit, offset+limit)
	}

	server.render(response, "motions", page)
}

func (server Server) motion(response http.ResponseWriter, request *http.Request) {
	motionKey := request.PathValue("motionKey")

	motion, err := loadMotion(request.Context(), server.Pool, motionKey)
	if err == pgx.ErrNoRows {
		http.NotFound(response, request)
		return
	}
	if err != nil {
		writeError(response, err)
		return
	}
	decisions, err := loadDecisions(request.Context(), server.Pool, motionKey)
	if err != nil {
		writeError(response, err)
		return
	}
	positions, err := loadPartyPositions(request.Context(), server.Pool, motionKey)
	if err != nil {
		writeError(response, err)
		return
	}
	categories, err := loadMotionCategories(request.Context(), server.Pool, motionKey)
	if err != nil {
		writeError(response, err)
		return
	}

	server.render(response, "motion", motionPage{
		Motion:     motion,
		Decisions:  decisions,
		Positions:  positions,
		Categories: categories,
	})
}

// partyLogo serves a party logo straight from the parties table. Logos change
// about as often as a party is founded, so they are cached hard; ServeContent
// handles conditional requests off the sync timestamp.
func (server Server) partyLogo(response http.ResponseWriter, request *http.Request) {
	var data []byte
	var contentType *string
	var syncedAt *time.Time
	err := server.Pool.QueryRow(request.Context(), `
		SELECT logo_data, logo_content_type, logo_synced_at
		FROM parties
		WHERE jurisdiction_key = $1
		  AND source_id = $2
		  AND logo_data IS NOT NULL
	`, "nl-tweede-kamer", request.PathValue("sourceID")).Scan(&data, &contentType, &syncedAt)
	if err == pgx.ErrNoRows {
		http.NotFound(response, request)
		return
	}
	if err != nil {
		writeError(response, err)
		return
	}

	// The stored type is sniffed at ingestion time and constrained to image
	// types, so it is safe to echo back; the fallback only guards older rows.
	mediaType := "application/octet-stream"
	if contentType != nil && strings.HasPrefix(*contentType, "image/") {
		mediaType = *contentType
	}
	modTime := time.Time{}
	if syncedAt != nil {
		modTime = *syncedAt
	}

	response.Header().Set("Content-Type", mediaType)
	response.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(response, request, "", modTime, bytes.NewReader(data))
}

func (server Server) partyLikeness(response http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	periods, err := analysis.LoadCabinetPeriods(request.Context(), server.Pool, "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}

	minCommon := clamp(parseInt(query.Get("minCommon"), 10), 1, 1000)
	period, err := selectedCabinetPeriod(periods, query.Get("period"))
	if err != nil {
		http.Error(response, "invalid period", http.StatusBadRequest)
		return
	}

	rows, err := analysis.LoadPartyLikeness(request.Context(), server.Pool, analysis.PartyLikenessOptions{
		Jurisdiction: "nl-tweede-kamer",
		DateFrom:     &period.StartedOn,
		DateTo:       period.EndedOn,
		MinCommon:    minCommon,
	})
	if err != nil {
		writeError(response, err)
		return
	}

	logos, err := analysis.LoadPartyLogoAvailability(request.Context(), server.Pool, "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}

	topRows := rows
	if len(topRows) > 10 {
		topRows = topRows[:10]
	}

	server.render(response, "party_likeness", partyLikenessPage{
		Parties:   likenessParties(rows, logos),
		Rows:      rows,
		TopRows:   topRows,
		Matrix:    likenessMatrix(rows),
		Logos:     logos,
		Periods:   periods,
		Period:    period.PeriodKey,
		MinCommon: minCommon,
	})
}

// partyComparison drills into a single cell of the likeness matrix: two parties,
// the motions they split on, and where those splits sit per onderwerp. It is the
// answer to "I am torn between these two, where do they actually differ?".
func (server Server) partyComparison(response http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	party1SourceID := strings.TrimSpace(query.Get("party1"))
	party2SourceID := strings.TrimSpace(query.Get("party2"))
	if party1SourceID == "" || party2SourceID == "" {
		http.Error(response, "missing party1 or party2", http.StatusBadRequest)
		return
	}
	if party1SourceID == party2SourceID {
		http.Error(response, "party1 and party2 must differ", http.StatusBadRequest)
		return
	}
	relation, ok := analysis.NormalizeComparisonRelation(query.Get("relation"))
	if !ok {
		http.Error(response, "invalid relation", http.StatusBadRequest)
		return
	}

	periods, err := analysis.LoadCabinetPeriods(request.Context(), server.Pool, "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}
	period, err := selectedCabinetPeriod(periods, query.Get("period"))
	if err != nil {
		http.Error(response, "invalid period", http.StatusBadRequest)
		return
	}

	minCommon := clamp(parseInt(query.Get("minCommon"), 10), 1, 1000)
	limit := clamp(parseInt(query.Get("limit"), 25), 1, 200)
	offset := max(parseInt(query.Get("offset"), 0), 0)
	category := query.Get("category")

	parties, err := analysis.LoadParties(request.Context(), server.Pool, analysis.PartyListOptions{
		Jurisdiction: "nl-tweede-kamer",
	})
	if err != nil {
		writeError(response, err)
		return
	}
	logos, err := analysis.LoadPartyLogoAvailability(request.Context(), server.Pool, "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}
	party1, found1 := findParty(parties, party1SourceID)
	party2, found2 := findParty(parties, party2SourceID)
	if !found1 || !found2 {
		http.NotFound(response, request)
		return
	}

	options := analysis.PartyComparisonOptions{
		Jurisdiction:   "nl-tweede-kamer",
		Party1SourceID: party1SourceID,
		Party2SourceID: party2SourceID,
		DateFrom:       &period.StartedOn,
		DateTo:         period.EndedOn,
	}
	comparison, err := analysis.LoadPartyComparison(request.Context(), server.Pool, options)
	if err != nil {
		writeError(response, err)
		return
	}
	motions, total, err := analysis.LoadComparisonMotions(request.Context(), server.Pool, analysis.ComparisonMotionOptions{
		PartyComparisonOptions: options,
		Relation:               relation,
		Category:               category,
		Limit:                  limit,
		Offset:                 offset,
	})
	if err != nil {
		writeError(response, err)
		return
	}

	link := func(relation string, category string, offset int) string {
		return partyComparisonURL(period.PeriodKey, minCommon, party1SourceID, party2SourceID, relation, category, limit, offset)
	}

	page := partyComparisonPage{
		Periods:    periods,
		Period:     period,
		MinCommon:  minCommon,
		Party1:     comparisonPartyView(party1, logos),
		Party2:     comparisonPartyView(party2, logos),
		Comparison: comparison,
		Categories: comparisonCategoryViews(comparison.Categories, category, link),
		Category:   category,
		Motions:    motions,
		Total:      total,
		Relation:   relation,
		Relations:  comparisonRelationViews(comparison, category, relation, link),
		Limit:      limit,
		Offset:     offset,
		BackURL:    partyLikenessURL(period.PeriodKey, minCommon),
		ClearURL:   link(relation, "", 0),
		SwapURL:    partyComparisonURL(period.PeriodKey, minCommon, party2SourceID, party1SourceID, relation, category, limit, 0),
	}
	if category != "" {
		page.CategoryName = comparisonCategoryName(comparison.Categories, category)
	}
	if offset > 0 {
		page.PrevURL = link(relation, category, max(offset-limit, 0))
	}
	if offset+limit < total {
		page.NextURL = link(relation, category, offset+limit)
	}

	server.render(response, "party_comparison", page)
}

func (server Server) partyFocus(response http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	parties, err := analysis.LoadParties(request.Context(), server.Pool, analysis.PartyListOptions{
		Jurisdiction: "nl-tweede-kamer",
	})
	if err != nil {
		writeError(response, err)
		return
	}
	periods, err := analysis.LoadCabinetPeriods(request.Context(), server.Pool, "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}

	minCommon := clamp(parseInt(query.Get("minCommon"), 10), 1, 1000)
	period, err := selectedCabinetPeriod(periods, query.Get("period"))
	if err != nil {
		http.Error(response, "invalid period", http.StatusBadRequest)
		return
	}

	page := partyFocusPage{
		Parties:   parties,
		Periods:   periods,
		Period:    period.PeriodKey,
		Party:     query.Get("party"),
		MinCommon: minCommon,
	}

	if page.Party != "" {
		focus, err := analysis.LoadPartyFocus(request.Context(), server.Pool, analysis.PartyFocusOptions{
			Jurisdiction:  "nl-tweede-kamer",
			PartySourceID: page.Party,
			DateFrom:      &period.StartedOn,
			DateTo:        period.EndedOn,
			MinCommon:     minCommon,
		})
		if err != nil {
			if analysis.IsNotFound(err) {
				http.NotFound(response, request)
				return
			}
			writeError(response, err)
			return
		}
		page.Focus = &focus
		page.Likeness = partyFocusLikenessViews(period.PeriodKey, minCommon, page.Party, focus.Likeness)
	}

	server.render(response, "party_focus", page)
}

func (server Server) coalitionAnalysis(response http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	periods, err := analysis.LoadCabinetPeriods(request.Context(), server.Pool, "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}
	period, err := selectedCabinetPeriod(periods, query.Get("period"))
	if err != nil {
		http.Error(response, "invalid period", http.StatusBadRequest)
		return
	}

	minCommon := clamp(parseInt(query.Get("minCommon"), 5), 1, 1000)
	coalition, err := analysis.LoadCoalitionAnalysis(request.Context(), server.Pool, analysis.CoalitionAnalysisOptions{
		Period:    period,
		MinCommon: minCommon,
	})
	if err != nil {
		writeError(response, err)
		return
	}

	server.render(response, "coalition_analysis", coalitionAnalysisPage{
		Periods:   periods,
		Period:    period,
		Analysis:  coalition,
		Parties:   coalitionPartyAlignmentViews(period.PeriodKey, minCommon, coalition.Parties),
		MinCommon: minCommon,
	})
}

func (server Server) coalitionMotions(response http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	partySourceID := query.Get("partySourceId")
	if partySourceID == "" {
		http.Error(response, "missing partySourceId", http.StatusBadRequest)
		return
	}
	relation, ok := analysis.NormalizeCoalitionRelation(query.Get("relation"))
	if !ok {
		http.Error(response, "invalid relation", http.StatusBadRequest)
		return
	}

	periods, err := analysis.LoadCabinetPeriods(request.Context(), server.Pool, "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}
	period, err := selectedCabinetPeriod(periods, query.Get("period"))
	if err != nil {
		http.Error(response, "invalid period", http.StatusBadRequest)
		return
	}

	limit := clamp(parseInt(query.Get("limit"), 100), 1, 500)
	offset := max(parseInt(query.Get("offset"), 0), 0)
	minCommon := clamp(parseInt(query.Get("minCommon"), 5), 1, 1000)
	motions, err := analysis.LoadCoalitionMotions(request.Context(), server.Pool, analysis.CoalitionMotionOptions{
		Period:        period,
		PartySourceID: partySourceID,
		Relation:      relation,
		Limit:         limit,
		Offset:        offset,
	})
	if err != nil {
		writeError(response, err)
		return
	}

	server.render(response, "coalition_motions", coalitionMotionsPage{
		Period:    period,
		PartyName: query.Get("partyName"),
		Relation:  relation,
		Motions:   motions,
		BackURL:   coalitionAnalysisURL(period.PeriodKey, minCommon),
		PrevURL:   coalitionMotionsURL(period.PeriodKey, partySourceID, query.Get("partyName"), relation, limit, max(offset-limit, 0), strconv.Itoa(minCommon)),
		NextURL:   coalitionMotionsURL(period.PeriodKey, partySourceID, query.Get("partyName"), relation, limit, offset+limit, strconv.Itoa(minCommon)),
		ShowPrev:  offset > 0,
		ShowNext:  len(motions) == limit,
		Limit:     limit,
		Offset:    offset,
		MinCommon: minCommon,
	})
}

func (server Server) votingCompass(response http.ResponseWriter, request *http.Request) {
	// Arriving without a profile means the visitor has not chosen a period,
	// subject, or party yet. The profile is required to answer, so redirect to
	// the settings page.
	if request.URL.RawQuery == "" {
		http.Redirect(response, request, "/stemwijzer/instellingen", http.StatusSeeOther)
		return
	}

	periods, err := analysis.LoadCabinetPeriods(request.Context(), server.Pool, "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}

	server.render(response, "voting_compass", votingCompassPage{
		Jurisdiction: "nl-tweede-kamer",
		Chamber:      "de Kamer",
		SettingsURL:  "/stemwijzer/instellingen",
		Periods:      periods,
	})
}

func (server Server) councils(kind analysis.CouncilKind) http.HandlerFunc {
	return func(response http.ResponseWriter, request *http.Request) {
		councils, err := analysis.ListCouncils(request.Context(), server.Pool, kind)
		if err != nil {
			writeError(response, err)
			return
		}
		server.render(response, "councils", councilsPage{Kind: kind, Copy: councilCopy[kind.Kind], Councils: councils})
	}
}

// loadCouncil resolves /{kind}/{council}: the slug must belong to that kind,
// so /gemeente/limburg is a 404 rather than the provincie.
func (server Server) loadCouncil(kind analysis.CouncilKind, response http.ResponseWriter, request *http.Request) (analysis.Council, bool) {
	council, err := analysis.LoadCouncil(request.Context(), server.Pool, kind.KeyPrefix+request.PathValue("council"))
	if err == nil && council.Kind.Kind != kind.Kind {
		err = pgx.ErrNoRows
	}
	if err != nil {
		if analysis.IsNotFound(err) {
			http.NotFound(response, request)
		} else {
			writeError(response, err)
		}
		return council, false
	}
	return council, true
}

func (server Server) councilCompass(kind analysis.CouncilKind) http.HandlerFunc {
	return func(response http.ResponseWriter, request *http.Request) {
		council, ok := server.loadCouncil(kind, response, request)
		if !ok {
			return
		}
		server.render(response, "voting_compass", votingCompassPage{
			Jurisdiction: council.JurisdictionKey,
			Chamber:      council.Chamber(),
			SettingsURL:  council.URL() + "/instellingen",
			Council:      &council,
		})
	}
}

func (server Server) councilCompassSettings(kind analysis.CouncilKind) http.HandlerFunc {
	return func(response http.ResponseWriter, request *http.Request) {
		council, ok := server.loadCouncil(kind, response, request)
		if !ok {
			return
		}
		page, err := server.loadCompassSettings(request.Context(), council.JurisdictionKey)
		if err != nil {
			writeError(response, err)
			return
		}
		page.Council = &council
		page.CompassURL = council.URL()
		server.render(response, "voting_compass_settings", page)
	}
}

func (server Server) votingCompassSettings(response http.ResponseWriter, request *http.Request) {
	page, err := server.loadCompassSettings(request.Context(), "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}
	page.Periods, err = analysis.LoadCabinetPeriods(request.Context(), server.Pool, "nl-tweede-kamer")
	if err != nil {
		writeError(response, err)
		return
	}
	page.CompassURL = "/stemwijzer"
	server.render(response, "voting_compass_settings", page)
}

// loadCompassSettings collects the themes and sitting parties a stemwijzer
// profile can choose from.
func (server Server) loadCompassSettings(ctx context.Context, jurisdiction string) (votingCompassSettingsPage, error) {
	page := votingCompassSettingsPage{Jurisdiction: jurisdiction}
	categories, err := categorize.LoadCategories(ctx, server.Pool, jurisdiction)
	if err != nil {
		return page, err
	}
	for _, category := range categories {
		if category.Kind == "hot_topic" {
			page.HotTopics = append(page.HotTopics, category)
		} else {
			page.Categories = append(page.Categories, category)
		}
	}
	page.Parties, err = analysis.LoadParties(ctx, server.Pool, analysis.PartyListOptions{
		Jurisdiction: jurisdiction,
		ActiveOnly:   true,
	})
	return page, err
}

func (server Server) compassResults(response http.ResponseWriter, request *http.Request) {
	sessionKey := request.PathValue("sessionKey")

	session, err := analysis.LoadCompassSession(request.Context(), server.Pool, sessionKey)
	if err != nil {
		if analysis.IsNotFound(err) {
			http.NotFound(response, request)
			return
		}
		writeError(response, err)
		return
	}

	results, err := analysis.ScoreCompassSession(request.Context(), server.Pool, session)
	if err != nil {
		writeError(response, err)
		return
	}

	page := compassResultsPage{Results: results, Chamber: "de Kamer"}
	if session.Jurisdiction != "nl-tweede-kamer" {
		council, err := analysis.LoadCouncil(request.Context(), server.Pool, session.Jurisdiction)
		if err != nil && !analysis.IsNotFound(err) {
			writeError(response, err)
			return
		}
		if err == nil {
			page.Council = &council
			page.Chamber = council.Chamber()
		}
	}
	server.render(response, "compass_results", page)
}

func (server Server) dataQuality(response http.ResponseWriter, request *http.Request) {
	summary, err := status.LoadSummary(request.Context(), server.Pool)
	if err != nil {
		writeError(response, err)
		return
	}
	backfill, err := status.LoadVoteBackfill(request.Context(), server.Pool, 0)
	if err != nil {
		writeError(response, err)
		return
	}
	runs, err := loadIngestionRuns(request.Context(), server.Pool, 20)
	if err != nil {
		writeError(response, err)
		return
	}
	runHealth, err := status.LoadIngestionRunHealth(request.Context(), server.Pool, time.Hour)
	if err != nil {
		writeError(response, err)
		return
	}

	server.render(response, "data_quality", dataQualityPage{
		Summary:                 summary,
		Backfill:                backfill,
		RunHealth:               runHealth,
		Runs:                    runs,
		BackfillBatchSize:       500,
		BackfillBatchesEstimate: ceilDiv(backfill.EligibleMotions, 500),
	})
}

func (server Server) render(response http.ResponseWriter, name string, data any) {
	tmpl := server.templates[name]
	if server.dev {
		parsed, err := parseTemplate(os.DirFS(diskRoot), name, server.dev)
		if err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		tmpl = parsed
	}

	var buffer bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buffer, "base", data); err != nil {
		writeError(response, err)
		return
	}
	response.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = response.Write(buffer.Bytes())
}

func loadIngestionRuns(ctx context.Context, pool *pgxpool.Pool, limit int) ([]ingestionRun, error) {
	rows, err := pool.Query(ctx, `
		SELECT id,
		       pipeline,
		       status,
		       COALESCE(stop_reason, '') AS stop_reason,
		       records_seen,
		       records_changed,
		       started_at
		FROM ingestion_runs
		ORDER BY started_at DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	runs := []ingestionRun{}
	for rows.Next() {
		var run ingestionRun
		if err := rows.Scan(&run.ID, &run.Pipeline, &run.Status, &run.StopReason, &run.RecordsSeen, &run.RecordsChanged, &run.StartedAt); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func loadMotions(ctx context.Context, pool *pgxpool.Pool, options motionListOptions) ([]motion, int, error) {
	var search *string
	if options.Search != "" {
		search = &options.Search
	}

	rows, err := pool.Query(ctx, `
		WITH subset AS (
			SELECT m.motion_key,
			       m.source_id,
			       m.number,
			       m.title,
			       m.subject,
			       m.status,
			       m.kind,
			       m.parliamentary_year,
			       m.proposed_at,
			       m.source_updated_at,
			       m.source_deleted,
			       m.votes_synced_at
			FROM motions m
			WHERE m.jurisdiction_key = $1
			  AND m.source_deleted = false
			  AND (
			    $2::text IS NULL
			    OR m.title ILIKE '%' || $2 || '%'
			    OR m.subject ILIKE '%' || $2 || '%'
			    OR m.number ILIKE '%' || $2 || '%'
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
		),
		paged AS (
			SELECT s.*,
			       count(*) OVER ()::int AS total
			FROM subset s
			ORDER BY proposed_at DESC NULLS LAST, source_updated_at DESC NULLS LAST
			LIMIT $3
			OFFSET $4
		)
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
		       p.total
		FROM paged p
		ORDER BY p.proposed_at DESC NULLS LAST, p.source_updated_at DESC NULLS LAST
	`, options.Jurisdiction, search, options.Limit, options.Offset, options.WithVotes, options.Category)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	motions := []motion{}
	total := 0
	for rows.Next() {
		var row motion
		if err := scanMotion(rows.Scan, &row); err != nil {
			return nil, 0, err
		}
		total = row.Total
		motions = append(motions, row)
	}
	return motions, total, rows.Err()
}

func loadMotion(ctx context.Context, pool *pgxpool.Pool, motionKey string) (motion, error) {
	var motion motion
	err := pool.QueryRow(ctx, `
		SELECT motion_key,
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
		       votes_synced_at,
		       bullet_points,
		       document_url,
		       (SELECT count(*)::int FROM decisions d WHERE d.motion_key = motions.motion_key AND d.source_deleted = false) AS decision_count,
		       (SELECT count(*)::int FROM votes v WHERE v.motion_key = motions.motion_key AND v.source_deleted = false) AS vote_count,
		       (SELECT COALESCE(SUM(CASE WHEN v.person_source_id IS NULL THEN COALESCE(v.party_size, 1) ELSE 1 END), 0)::int FROM votes v WHERE v.motion_key = motions.motion_key AND v.source_deleted = false AND v.mistake = false AND v.vote_type = 'Voor') AS votes_for,
		       (SELECT COALESCE(SUM(CASE WHEN v.person_source_id IS NULL THEN COALESCE(v.party_size, 1) ELSE 1 END), 0)::int FROM votes v WHERE v.motion_key = motions.motion_key AND v.source_deleted = false AND v.mistake = false AND v.vote_type = 'Tegen') AS votes_against,
		       1 AS total
		FROM motions
		WHERE motion_key = $1
	`, motionKey).Scan(
		&motion.MotionKey,
		&motion.SourceID,
		&motion.Number,
		&motion.Title,
		&motion.Subject,
		&motion.Status,
		&motion.Kind,
		&motion.ParliamentaryYear,
		&motion.ProposedAt,
		&motion.SourceUpdatedAt,
		&motion.SourceDeleted,
		&motion.VotesSyncedAt,
		&motion.BulletPoints,
		&motion.DocumentURL,
		&motion.DecisionCount,
		&motion.VoteCount,
		&motion.VotesFor,
		&motion.VotesAgainst,
		&motion.Total,
	)
	return motion, err
}

func loadDecisions(ctx context.Context, pool *pgxpool.Pool, motionKey string) ([]decision, error) {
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

	decisions := []decision{}
	for rows.Next() {
		var decision decision
		if err := rows.Scan(
			&decision.DecisionKey,
			&decision.SourceID,
			&decision.DecisionType,
			&decision.DecisionText,
			&decision.Status,
			&decision.DecisionOrder,
			&decision.VoteCount,
			&decision.MistakeCount,
		); err != nil {
			return nil, err
		}
		decisions = append(decisions, decision)
	}
	return decisions, rows.Err()
}

func loadPartyPositions(ctx context.Context, pool *pgxpool.Pool, motionKey string) ([]partyPosition, error) {
	rows, err := pool.Query(ctx, `
		SELECT COALESCE(party_name, actor_name, party_source_id, 'unknown') AS party_name,
		       party_source_id,
		       COALESCE(SUM(CASE WHEN person_source_id IS NULL THEN COALESCE(party_size, 1) ELSE 1 END) FILTER (WHERE vote_type = 'Voor'), 0)::int AS votes_for,
		       COALESCE(SUM(CASE WHEN person_source_id IS NULL THEN COALESCE(party_size, 1) ELSE 1 END) FILTER (WHERE vote_type = 'Tegen'), 0)::int AS votes_against,
		       SUM(CASE WHEN person_source_id IS NULL THEN COALESCE(party_size, 1) ELSE 1 END)::int AS total_votes
		FROM votes
		WHERE motion_key = $1
		  AND source_deleted = false
		  AND mistake = false
		  AND vote_type IN ('Voor', 'Tegen')
		GROUP BY COALESCE(party_name, actor_name, party_source_id, 'unknown'), party_source_id
		ORDER BY party_name
	`, motionKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	positions := []partyPosition{}
	for rows.Next() {
		var position partyPosition
		if err := rows.Scan(&position.PartyName, &position.PartySourceID, &position.VotesFor, &position.VotesAgainst, &position.TotalVotes); err != nil {
			return nil, err
		}
		position.Position = string(politics.PartyPosition(position.VotesFor, position.VotesAgainst))
		positions = append(positions, position)
	}
	return positions, rows.Err()
}

func loadRecentVotedMotions(ctx context.Context, pool *pgxpool.Pool, jurisdiction string, limit int) ([]votedMotion, error) {
	rows, err := pool.Query(ctx, `
		WITH recent AS (
			SELECT motion_key, number, title, subject, proposed_at, source_updated_at
			FROM motions
			WHERE jurisdiction_key = $1
			  AND source_deleted = false
			  AND EXISTS (
			    SELECT 1
			    FROM votes v
			    WHERE v.motion_key = motions.motion_key
			      AND v.source_deleted = false
			      AND v.mistake = false
			      AND v.vote_type IN ('Voor', 'Tegen')
			  )
			ORDER BY proposed_at DESC NULLS LAST, source_updated_at DESC NULLS LAST, motion_key
			LIMIT $2
		)
		SELECT m.motion_key,
		       m.number,
		       m.title,
		       m.subject,
		       m.proposed_at,
		       COALESCE(SUM(CASE WHEN v.person_source_id IS NULL THEN COALESCE(v.party_size, 1) ELSE 1 END) FILTER (WHERE v.vote_type = 'Voor'), 0)::int AS votes_for,
		       COALESCE(SUM(CASE WHEN v.person_source_id IS NULL THEN COALESCE(v.party_size, 1) ELSE 1 END) FILTER (WHERE v.vote_type = 'Tegen'), 0)::int AS votes_against
		FROM recent m
		JOIN votes v ON v.motion_key = m.motion_key
		            AND v.source_deleted = false
		            AND v.mistake = false
		            AND v.vote_type IN ('Voor', 'Tegen')
		GROUP BY m.motion_key, m.number, m.title, m.subject, m.proposed_at, m.source_updated_at
		ORDER BY m.proposed_at DESC NULLS LAST, m.source_updated_at DESC NULLS LAST, m.motion_key
	`, jurisdiction, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	motions := []votedMotion{}
	for rows.Next() {
		var motion votedMotion
		if err := rows.Scan(&motion.MotionKey, &motion.Number, &motion.Title, &motion.Subject, &motion.ProposedAt, &motion.VotesFor, &motion.VotesAgainst); err != nil {
			return nil, err
		}
		motions = append(motions, motion)
	}
	return motions, rows.Err()
}

func loadMotionCategories(ctx context.Context, pool *pgxpool.Pool, motionKey string) ([]motionCategory, error) {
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

	categories := []motionCategory{}
	for rows.Next() {
		var category motionCategory
		if err := rows.Scan(&category.CategoryKey, &category.Name, &category.Kind); err != nil {
			return nil, err
		}
		categories = append(categories, category)
	}
	return categories, rows.Err()
}

type scanner func(dest ...any) error

func scanMotion(scan scanner, motion *motion) error {
	return scan(
		&motion.MotionKey,
		&motion.SourceID,
		&motion.Number,
		&motion.Title,
		&motion.Subject,
		&motion.Status,
		&motion.Kind,
		&motion.ParliamentaryYear,
		&motion.ProposedAt,
		&motion.SourceUpdatedAt,
		&motion.SourceDeleted,
		&motion.VotesSyncedAt,
		&motion.DecisionCount,
		&motion.VoteCount,
		&motion.VotesFor,
		&motion.VotesAgainst,
		&motion.Total,
	)
}

type homePage struct {
	Summary status.SiteStats
	Recent  []votedMotion
}

type aboutPage struct {
	Summary     status.SiteStats
	FirstMotion *time.Time
	LastMotion  *time.Time
}

type votedMotion struct {
	MotionKey    string
	Number       *string
	Title        *string
	Subject      *string
	ProposedAt   *time.Time
	VotesFor     int
	VotesAgainst int
}

type motionsPage struct {
	BasePath   string
	Council    *analysis.Council
	BackURL    string
	BackLabel  string
	Motions    []motion
	Total      int
	Limit      int
	Offset     int
	Search     string
	WithVotes  bool
	Category   string
	Categories []categorize.Category
	PrevURL    string
	NextURL    string
}

type motionPage struct {
	Motion     motion
	Decisions  []decision
	Positions  []partyPosition
	Categories []motionCategory
}

type motionCategory struct {
	CategoryKey string
	Name        string
	Kind        string
}

type partyLikenessPage struct {
	Parties   []likenessParty
	Rows      []analysis.PartyLikeness
	TopRows   []analysis.PartyLikeness
	Matrix    map[string]map[string]analysis.PartyLikeness
	Logos     map[string]bool
	Periods   []analysis.CabinetPeriod
	Period    string
	MinCommon int
}

type partyComparisonPage struct {
	Periods      []analysis.CabinetPeriod
	Period       analysis.CabinetPeriod
	MinCommon    int
	Party1       likenessParty
	Party2       likenessParty
	Comparison   analysis.PartyComparison
	Categories   []comparisonCategoryView
	Category     string
	CategoryName string
	Motions      []analysis.ComparisonMotion
	Total        int
	Relation     string
	Relations    []comparisonRelationView
	Limit        int
	Offset       int
	BackURL      string
	ClearURL     string
	SwapURL      string
	PrevURL      string
	NextURL      string
}

type comparisonCategoryView struct {
	analysis.ComparisonCategory
	URL      string
	Selected bool
}

// comparisonRelationView is one option of the oneens/eens/alles toggle above the
// motion list. Counts follow the category filter so the toggle never promises
// more motions than the list can show.
type comparisonRelationView struct {
	Key      string
	Label    string
	Count    int
	URL      string
	Selected bool
}

type partyFocusPage struct {
	Parties   []analysis.Party
	Periods   []analysis.CabinetPeriod
	Period    string
	Party     string
	MinCommon int
	Focus     *analysis.PartyFocus
	Likeness  []partyFocusLikenessView
}

type partyFocusLikenessView struct {
	analysis.PartyLikeness
	CompareURL string
}

type coalitionAnalysisPage struct {
	Periods   []analysis.CabinetPeriod
	Period    analysis.CabinetPeriod
	Analysis  analysis.CoalitionAnalysis
	Parties   []coalitionPartyAlignmentView
	MinCommon int
}

type coalitionMotionsPage struct {
	Period    analysis.CabinetPeriod
	PartyName string
	Relation  string
	Motions   []analysis.CoalitionMotion
	BackURL   string
	PrevURL   string
	NextURL   string
	ShowPrev  bool
	ShowNext  bool
	Limit     int
	Offset    int
	MinCommon int
}

type councilsPage struct {
	Kind     analysis.CouncilKind
	Copy     councilsCopy
	Councils []analysis.CouncilSummary
}

type councilsCopy struct {
	Title       string // page heading and nav label
	Body        string // eyebrow: who votes
	Lead        string
	Description string
	// Coverage says the list is short because few sources publish votes.
	Coverage string
	Empty    string
}

var councilCopy = map[string]councilsCopy{
	analysis.Municipality.Kind: {
		Title:       "Gemeenten",
		Body:        "Gemeenteraad",
		Lead:        "Kies een gemeente om te stemmen op moties uit de gemeenteraad en te zien welke fracties het vaakst hetzelfde stemden als u.",
		Description: "Stemgedrag in de gemeenteraad: stem op raadsmoties en zie welke fracties het vaakst hetzelfde stemden als u.",
		Empty:       "Nog geen gemeenten beschikbaar.",
	},
	analysis.Province.Kind: {
		Title:       "Provincies",
		Body:        "Provinciale Staten",
		Lead:        "Kies een provincie om te stemmen op moties uit Provinciale Staten en te vergelijken met de fracties.",
		Description: "Stemgedrag in Provinciale Staten: stem op statenmoties en zie welke fracties het vaakst hetzelfde stemden als u.",
		Coverage:    "Alleen provincies die stemuitslagen per fractie publiceren, staan in dit overzicht.",
		Empty:       "Nog geen provincies beschikbaar.",
	},
	analysis.WaterBoard.Kind: {
		Title:       "Waterschappen",
		Body:        "Algemeen bestuur",
		Lead:        "Kies een waterschap om te stemmen op moties uit het algemeen bestuur en te vergelijken met de fracties.",
		Description: "Stemgedrag in het waterschap: stem op moties uit het algemeen bestuur en zie welke fracties het vaakst hetzelfde stemden als u.",
		Coverage:    "Alleen waterschappen die stemuitslagen per fractie publiceren, staan in dit overzicht. Geborgde zetels zijn buiten beschouwing gelaten omdat zij niet gekozen worden.",
		Empty:       "Nog geen waterschappen beschikbaar.",
	},
}

type votingCompassPage struct {
	Jurisdiction string
	Chamber      string
	SettingsURL  string
	Council      *analysis.Council
	Periods      []analysis.CabinetPeriod
}

type votingCompassSettingsPage struct {
	Jurisdiction string
	CompassURL   string
	Council      *analysis.Council
	Periods      []analysis.CabinetPeriod
	HotTopics    []categorize.Category
	Categories   []categorize.Category
	Parties      []analysis.Party
}

// TopicsStep and PartiesStep number the settings steps: a council has no
// periods to choose, and a gemeente no themes yet.
func (page votingCompassSettingsPage) TopicsStep() int {
	if len(page.Periods) > 0 {
		return 2
	}
	return 1
}

func (page votingCompassSettingsPage) PartiesStep() int {
	if len(page.Categories) > 0 {
		return page.TopicsStep() + 1
	}
	return page.TopicsStep()
}

type compassResultsPage struct {
	Results analysis.CompassResults
	Chamber string
	Council *analysis.Council
}

type dataQualityPage struct {
	Summary                 status.Summary
	Backfill                status.VoteBackfill
	RunHealth               status.IngestionRunHealth
	Runs                    []ingestionRun
	BackfillBatchSize       int64
	BackfillBatchesEstimate int64
}

type coalitionPartyAlignmentView struct {
	analysis.CoalitionPartyAlignment
	WithURL    string
	AgainstURL string
}

type likenessParty struct {
	SourceID  string
	ShortName string
	HasLogo   bool
	// Monogram stands in for the logo of parties that have none, so every axis
	// label occupies the same square regardless.
	Monogram string
}

type ingestionRun struct {
	ID             int64
	Pipeline       string
	Status         string
	StopReason     string
	RecordsSeen    int
	RecordsChanged int
	StartedAt      time.Time
}

type motionListOptions struct {
	Jurisdiction string
	Search       string
	WithVotes    bool
	Category     string
	Limit        int
	Offset       int
}

type motion struct {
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
	Total             int
}

type decision struct {
	DecisionKey   string
	SourceID      string
	DecisionType  *string
	DecisionText  *string
	Status        *string
	DecisionOrder *int
	VoteCount     int
	MistakeCount  int
}

type partyPosition struct {
	PartyName     string
	PartySourceID *string
	Position      string
	VotesFor      int
	VotesAgainst  int
	TotalVotes    int
}

func motionsURL(search string, withVotes bool, category string, limit int, offset int) string {
	return motionsPathURL("/moties", search, withVotes, category, limit, offset)
}

func motionsPathURL(basePath string, search string, withVotes bool, category string, limit int, offset int) string {
	query := url.Values{}
	if search != "" {
		query.Set("search", search)
	}
	if withVotes {
		query.Set("withVotes", "true")
	}
	if category != "" {
		query.Set("category", category)
	}
	if limit != 25 {
		query.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		query.Set("offset", strconv.Itoa(offset))
	}
	if encoded := query.Encode(); encoded != "" {
		return basePath + "?" + encoded
	}
	return basePath
}

func likenessParties(rows []analysis.PartyLikeness, logos map[string]bool) []likenessParty {
	seen := map[string]string{}
	for _, row := range rows {
		seen[row.Party1SourceID] = row.Party1Name
		seen[row.Party2SourceID] = row.Party2Name
	}

	parties := make([]likenessParty, 0, len(seen))
	for sourceID, name := range seen {
		parties = append(parties, likenessParty{
			SourceID:  sourceID,
			ShortName: name,
			HasLogo:   logos[sourceID],
			Monogram:  partyMonogram(name),
		})
	}
	sort.Slice(parties, func(i, j int) bool {
		return strings.ToLower(parties[i].ShortName) < strings.ToLower(parties[j].ShortName)
	})
	return parties
}

// partyMonogram shortens a party name to something that still fits a logo-sized
// square: an existing abbreviation is kept whole, a longer name collapses to the
// initials of its words ("Groep Markuszower" -> "GM").
func partyMonogram(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "?"
	}
	if len([]rune(trimmed)) <= 4 {
		return strings.ToUpper(trimmed)
	}

	words := strings.FieldsFunc(trimmed, func(character rune) bool {
		return character == ' ' || character == '-' || character == '/'
	})
	if len(words) > 1 {
		initials := make([]rune, 0, 3)
		for _, word := range words {
			if len(initials) == 3 {
				break
			}
			initials = append(initials, []rune(strings.ToUpper(word))[0])
		}
		return string(initials)
	}

	return string([]rune(strings.ToUpper(trimmed))[:3])
}

func likenessMatrix(rows []analysis.PartyLikeness) map[string]map[string]analysis.PartyLikeness {
	matrix := map[string]map[string]analysis.PartyLikeness{}
	for _, row := range rows {
		if matrix[row.Party1SourceID] == nil {
			matrix[row.Party1SourceID] = map[string]analysis.PartyLikeness{}
		}
		if matrix[row.Party2SourceID] == nil {
			matrix[row.Party2SourceID] = map[string]analysis.PartyLikeness{}
		}
		matrix[row.Party1SourceID][row.Party2SourceID] = row
		matrix[row.Party2SourceID][row.Party1SourceID] = analysis.PartyLikeness{
			Party1SourceID: row.Party2SourceID,
			Party1Name:     row.Party2Name,
			Party2SourceID: row.Party1SourceID,
			Party2Name:     row.Party1Name,
			CommonMotions:  row.CommonMotions,
			SameVotes:      row.SameVotes,
			Similarity:     row.Similarity,
		}
	}
	return matrix
}

func likenessValue(matrix map[string]map[string]analysis.PartyLikeness, rowID string, columnID string) string {
	if rowID == columnID {
		return "-"
	}
	row := matrix[rowID]
	if row == nil {
		return ""
	}
	cell, ok := row[columnID]
	if !ok {
		return ""
	}
	return fmt.Sprintf("%.0f%%", cell.Similarity)
}

func coalitionPartyAlignmentViews(periodKey string, minCommon int, parties []analysis.CoalitionPartyAlignment) []coalitionPartyAlignmentView {
	views := make([]coalitionPartyAlignmentView, 0, len(parties))
	for _, party := range parties {
		view := coalitionPartyAlignmentView{CoalitionPartyAlignment: party}
		if party.PartySourceID != nil {
			if party.WithCoalition > 0 {
				view.WithURL = coalitionMotionsURL(periodKey, *party.PartySourceID, party.PartyName, "with", 100, 0, strconv.Itoa(minCommon))
			}
			if party.AgainstCoalition > 0 {
				view.AgainstURL = coalitionMotionsURL(periodKey, *party.PartySourceID, party.PartyName, "against", 100, 0, strconv.Itoa(minCommon))
			}
		}
		views = append(views, view)
	}
	return views
}

func findParty(parties []analysis.Party, sourceID string) (analysis.Party, bool) {
	for _, party := range parties {
		if party.SourceID == sourceID {
			return party, true
		}
	}
	return analysis.Party{}, false
}

func comparisonPartyView(party analysis.Party, logos map[string]bool) likenessParty {
	return likenessParty{
		SourceID:  party.SourceID,
		ShortName: party.ShortName,
		HasLogo:   logos[party.SourceID],
		Monogram:  partyMonogram(party.ShortName),
	}
}

func comparisonCategoryViews(categories []analysis.ComparisonCategory, selected string, link func(relation string, category string, offset int) string) []comparisonCategoryView {
	views := make([]comparisonCategoryView, 0, len(categories))
	for _, category := range categories {
		views = append(views, comparisonCategoryView{
			ComparisonCategory: category,
			// A category is a lens on the disagreements, so following one always
			// lands on the oneens list rather than keeping a stale relation.
			URL:      link("disagree", category.CategoryKey, 0),
			Selected: category.CategoryKey == selected,
		})
	}
	return views
}

func comparisonCategoryName(categories []analysis.ComparisonCategory, categoryKey string) string {
	for _, category := range categories {
		if category.CategoryKey == categoryKey {
			return category.Name
		}
	}
	return categoryKey
}

func comparisonRelationViews(comparison analysis.PartyComparison, category string, selected string, link func(relation string, category string, offset int) string) []comparisonRelationView {
	same, different, common := comparison.SameVotes, comparison.DifferentVotes, comparison.CommonMotions
	if category != "" {
		same, different, common = 0, 0, 0
		for _, row := range comparison.Categories {
			if row.CategoryKey == category {
				same, different, common = row.SameVotes, row.DifferentVotes, row.CommonMotions
				break
			}
		}
	}

	views := []comparisonRelationView{
		{Key: "disagree", Label: "Oneens", Count: different},
		{Key: "agree", Label: "Eens", Count: same},
		{Key: "all", Label: "Alles", Count: common},
	}
	for index := range views {
		views[index].URL = link(views[index].Key, category, 0)
		views[index].Selected = views[index].Key == selected
	}
	return views
}

func partyFocusLikenessViews(periodKey string, minCommon int, partySourceID string, rows []analysis.PartyLikeness) []partyFocusLikenessView {
	views := make([]partyFocusLikenessView, 0, len(rows))
	for _, row := range rows {
		views = append(views, partyFocusLikenessView{
			PartyLikeness: row,
			CompareURL:    partyComparisonURL(periodKey, minCommon, partySourceID, row.Party2SourceID, "disagree", "", 25, 0),
		})
	}
	return views
}

func partyLikenessURL(periodKey string, minCommon int) string {
	query := url.Values{}
	query.Set("period", periodKey)
	if minCommon != 10 {
		query.Set("minCommon", strconv.Itoa(minCommon))
	}
	return "/partijgelijkenis?" + query.Encode()
}

func partyComparisonURL(periodKey string, minCommon int, party1SourceID string, party2SourceID string, relation string, category string, limit int, offset int) string {
	query := url.Values{}
	query.Set("period", periodKey)
	query.Set("party1", party1SourceID)
	query.Set("party2", party2SourceID)
	if minCommon != 10 {
		query.Set("minCommon", strconv.Itoa(minCommon))
	}
	if relation != "" && relation != "disagree" {
		query.Set("relation", relation)
	}
	if category != "" {
		query.Set("category", category)
	}
	if limit != 25 {
		query.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		query.Set("offset", strconv.Itoa(offset))
	}
	return "/partijgelijkenis/vergelijk?" + query.Encode()
}

// compareURL links a likeness matrix cell to the comparison page, and returns
// empty for the diagonal and for pairs with too little shared history — those
// cells have no number to click.
func compareURL(matrix map[string]map[string]analysis.PartyLikeness, rowID string, columnID string, periodKey string, minCommon int) string {
	if rowID == columnID {
		return ""
	}
	row, ok := matrix[rowID]
	if !ok {
		return ""
	}
	if _, ok := row[columnID]; !ok {
		return ""
	}
	return partyComparisonURL(periodKey, minCommon, rowID, columnID, "disagree", "", 25, 0)
}

func coalitionAnalysisURL(periodKey string, minCommon int) string {
	query := url.Values{}
	query.Set("period", periodKey)
	if minCommon != 5 {
		query.Set("minCommon", strconv.Itoa(minCommon))
	}
	return "/coalitie?" + query.Encode()
}

func coalitionMotionsURL(periodKey string, partySourceID string, partyName string, relation string, limit int, offset int, minCommon string) string {
	query := url.Values{}
	query.Set("period", periodKey)
	query.Set("partySourceId", partySourceID)
	query.Set("partyName", partyName)
	query.Set("relation", relation)
	if limit != 100 {
		query.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		query.Set("offset", strconv.Itoa(offset))
	}
	if minCommon != "" && minCommon != "5" {
		query.Set("minCommon", minCommon)
	}
	return "/coalitie/moties?" + query.Encode()
}

func selectedCabinetPeriod(periods []analysis.CabinetPeriod, periodKey string) (analysis.CabinetPeriod, error) {
	if periodKey == "" {
		if len(periods) == 0 {
			return analysis.CabinetPeriod{}, pgx.ErrNoRows
		}
		return periods[0], nil
	}
	for _, period := range periods {
		if period.PeriodKey == periodKey {
			return period, nil
		}
	}
	return analysis.CabinetPeriod{}, pgx.ErrNoRows
}

func fallback(values ...any) string {
	for _, value := range values {
		switch typed := value.(type) {
		case nil:
			continue
		case string:
			if strings.TrimSpace(typed) != "" {
				return typed
			}
		case *string:
			if typed != nil && strings.TrimSpace(*typed) != "" {
				return *typed
			}
		default:
			text := fmt.Sprint(value)
			if strings.TrimSpace(text) != "" && text != "<nil>" {
				return text
			}
		}
	}
	return ""
}

var (
	motionPreamble = regexp.MustCompile(`(?i)^(nader )?(gewijzigde )?motie van (het lid|de leden) .*? over `)
	motionReplaces = regexp.MustCompile(`(?i)\s*\(t\.v\.v\.[^)]*\)\s*$`)
)

func stellingValue(values ...any) string {
	text := strings.TrimSpace(fallback(values...))
	text = motionPreamble.ReplaceAllString(text, "")
	text = strings.TrimSpace(motionReplaces.ReplaceAllString(text, ""))
	if text == "" {
		return ""
	}
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:]
}

func dateValue(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.Format("2006-01-02")
}

func timeValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case time.Time:
		return typed.Format("2006-01-02 15:04")
	case *time.Time:
		if typed == nil {
			return ""
		}
		return typed.Format("2006-01-02 15:04")
	default:
		return fmt.Sprint(value)
	}
}

func percentValue(numerator int64, denominator int64) string {
	if denominator == 0 {
		return "0.0%"
	}
	return fmt.Sprintf("%.1f%%", (float64(numerator)/float64(denominator))*100)
}

func positieLabel(position string) string {
	switch position {
	case "FOR":
		return "Voor"
	case "AGAINST":
		return "Tegen"
	case "NEUTRAL":
		return "Neutraal"
	}
	return position
}

var dictumBullet = regexp.MustCompile(`(?i)^\s*(verzoekt|vraagt|draagt|roept|geeft|spreekt|keurt|zegt|nodigt|verzoeken|vragen|dragen|roepen|geven|spreken)\b`)

type motionDictum struct {
	Asks    []string
	Reasons []string
}

// splitDictum folds the considerations and keeps the request open: as on
// the old site, everything before the first request is reasoning, and
// everything from there on belongs to it. Without a recognisable request
// every bullet stays visible.
func splitDictum(bullets []string) motionDictum {
	for index, bullet := range bullets {
		if dictumBullet.MatchString(bullet) {
			return motionDictum{Asks: bullets[index:], Reasons: bullets[:index]}
		}
	}
	return motionDictum{Asks: bullets}
}

// document_url is the kamerstuk xml that ingest downloads, the same address
// serves a readable page as .html; other urls (pdf) pass through
func officialTextURL(value *string) string {
	if value == nil {
		return ""
	}
	if strings.HasSuffix(*value, ".xml") {
		return strings.TrimSuffix(*value, ".xml") + ".html"
	}
	return *value
}

// shareValue returns part's share of a whole as a CSS percentage, for
// sizing the segments of a votebar.
func shareValue(part int, rest int) string {
	total := part + rest
	if total == 0 {
		return "0%"
	}
	return fmt.Sprintf("%.1f%%", (float64(part)/float64(total))*100)
}

// tintStyle shades a party-likeness matrix cell: the more alike two parties
// vote, the deeper the Kamer blue.
func tintStyle(matrix map[string]map[string]analysis.PartyLikeness, rowID string, columnID string) template.CSS {
	if rowID == columnID {
		return ""
	}
	row, ok := matrix[rowID]
	if !ok {
		return ""
	}
	cell, ok := row[columnID]
	if !ok {
		return ""
	}
	alpha := cell.Similarity / 100 * 0.32
	return template.CSS(fmt.Sprintf("background: rgba(33, 65, 143, %.3f)", alpha))
}

func ceilDiv(numerator int64, denominator int64) int64 {
	if denominator <= 0 || numerator <= 0 {
		return 0
	}
	return (numerator + denominator - 1) / denominator
}

func writeError(response http.ResponseWriter, err error) {
	if RequestGaveUp(err) {
		WriteBusy(response)
		return
	}
	fmt.Println(err)
	Uncacheable(response)
	http.Error(response, "internal server error", http.StatusInternalServerError)
}

func parseInt(value string, fallback int) int {
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func clamp(value int, minValue int, maxValue int) int {
	return min(max(value, minValue), maxValue)
}
