package categorize

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/cache"
)

type Category struct {
	CategoryKey string
	Name        string
	Kind        string
	Keywords    []string
}

type Matcher struct {
	categories []compiledCategory
}

type compiledCategory struct {
	categoryKey string
	patterns    []*regexp.Regexp
}

// NewMatcher compiles keyword patterns that match whole words only, so a
// keyword like "eu" does not match inside "euro". Boundaries are based on
// Unicode letters/digits because Go's \b is ASCII-only and mishandles Dutch
// diacritics such as "patiënt". A keyword ending in * matches every word that
// starts with it, for compounds: "dijk*" matches "dijkversterking".
func NewMatcher(categories []Category) (*Matcher, error) {
	compiled := make([]compiledCategory, 0, len(categories))
	for _, category := range categories {
		patterns := make([]*regexp.Regexp, 0, len(category.Keywords))
		for _, keyword := range category.Keywords {
			keyword = strings.ToLower(strings.TrimSpace(keyword))
			if keyword == "" {
				continue
			}
			end := `([^\p{L}\p{N}]|$)`
			if prefix, ok := strings.CutSuffix(keyword, "*"); ok {
				keyword, end = prefix, ""
			}
			pattern, err := regexp.Compile(`(^|[^\p{L}\p{N}])` + regexp.QuoteMeta(keyword) + end)
			if err != nil {
				return nil, fmt.Errorf("compile keyword %q for category %s: %w", keyword, category.CategoryKey, err)
			}
			patterns = append(patterns, pattern)
		}
		compiled = append(compiled, compiledCategory{
			categoryKey: category.CategoryKey,
			patterns:    patterns,
		})
	}
	return &Matcher{categories: compiled}, nil
}

// Match returns the category keys whose keywords appear in the motion's
// title or subject. A motion can match multiple categories.
func (matcher *Matcher) Match(title *string, subject *string) []string {
	return matcher.MatchText(stringValue(title) + " " + stringValue(subject))
}

// contextHits is how often a category's keywords must occur in a motion's
// considerations to count. Those are long and full of asides ("financiële
// middelen", "economische ontwikkeling"), where one mention says little.
const contextHits = 2

// MatchMotion matches a council motion: one keyword in core (title and asks)
// is enough, the context (the considerations) needs contextHits mentions.
func (matcher *Matcher) MatchMotion(core string, context string) []string {
	core = strings.ToLower(core)
	context = strings.ToLower(context)
	matches := []string{}
	for _, category := range matcher.categories {
		hits := 0
		for _, pattern := range category.patterns {
			if pattern.MatchString(core) {
				hits = contextHits
				break
			}
			hits += len(pattern.FindAllStringIndex(context, contextHits))
			if hits >= contextHits {
				break
			}
		}
		if hits >= contextHits {
			matches = append(matches, category.categoryKey)
		}
	}
	return matches
}

// MatchText returns the category keys whose keywords appear in text.
func (matcher *Matcher) MatchText(text string) []string {
	searchText := strings.ToLower(strings.TrimSpace(text))
	if searchText == "" {
		return nil
	}

	matches := []string{}
	for _, category := range matcher.categories {
		for _, pattern := range category.patterns {
			if pattern.MatchString(searchText) {
				matches = append(matches, category.categoryKey)
				break
			}
		}
	}
	return matches
}

func LoadCategories(ctx context.Context, pool *pgxpool.Pool, jurisdiction string) ([]Category, error) {
	if jurisdiction == "" {
		jurisdiction = "nl-tweede-kamer"
	}

	cacheKey := "categorize:categories:" + jurisdiction
	if cached, ok := cache.Global().Get(cacheKey); ok {
		return copyCategories(cached.([]Category)), nil
	}

	// A jurisdiction has its own themes (the Kamer) or shares those of its
	// kind (every provincie the same set).
	rows, err := pool.Query(ctx, `
		SELECT category_key, name, kind, keywords
		FROM categories
		WHERE jurisdiction_key = $1
		   OR jurisdiction_kind = (SELECT kind FROM jurisdictions WHERE jurisdiction_key = $1)
		ORDER BY kind, name
	`, jurisdiction)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	categories := []Category{}
	for rows.Next() {
		var category Category
		if err := rows.Scan(&category.CategoryKey, &category.Name, &category.Kind, &category.Keywords); err != nil {
			return nil, err
		}
		categories = append(categories, category)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	cache.Global().Set(cacheKey, copyCategories(categories))
	return categories, nil
}

func copyCategories(src []Category) []Category {
	if src == nil {
		return nil
	}
	dst := make([]Category, len(src))
	copy(dst, src)
	return dst
}

type Options struct {
	Jurisdiction string
	BatchSize    int
	MaxMotions   int
	Recategorize bool
}

type Stats struct {
	MotionsSeen    int
	MotionsMatched int
	Assignments    int
}

// ErrNoCategories means the jurisdiction has no themes to assign.
var ErrNoCategories = errors.New("no categories found")

// Run assigns categories to motions that have not been categorized yet.
// Motions are marked with categorized_at even when nothing matches, so each
// motion is evaluated once; use Recategorize after changing keywords.
func Run(ctx context.Context, pool *pgxpool.Pool, options Options) (Stats, error) {
	jurisdiction := options.Jurisdiction
	if jurisdiction == "" {
		jurisdiction = "nl-tweede-kamer"
	}
	batchSize := options.BatchSize
	if batchSize <= 0 {
		batchSize = 500
	}

	if options.Recategorize {
		if err := clearAssignments(ctx, pool, jurisdiction); err != nil {
			return Stats{}, err
		}
	}

	categories, err := LoadCategories(ctx, pool, jurisdiction)
	if err != nil {
		return Stats{}, err
	}
	if len(categories) == 0 {
		return Stats{}, fmt.Errorf("%w for jurisdiction %s, run migrate first", ErrNoCategories, jurisdiction)
	}
	matcher, err := NewMatcher(categories)
	if err != nil {
		return Stats{}, err
	}

	stats := Stats{}
	for page := 1; ; page++ {
		limit := batchSize
		if options.MaxMotions > 0 && options.MaxMotions-stats.MotionsSeen < limit {
			limit = options.MaxMotions - stats.MotionsSeen
		}
		if limit <= 0 {
			break
		}

		motions, err := loadUncategorizedMotions(ctx, pool, jurisdiction, limit, jurisdiction != "nl-tweede-kamer")
		if err != nil {
			return stats, err
		}
		if len(motions) == 0 {
			break
		}

		matched, assignments, err := storeAssignments(ctx, pool, matcher, motions)
		if err != nil {
			return stats, err
		}

		stats.MotionsSeen += len(motions)
		stats.MotionsMatched += matched
		stats.Assignments += assignments
		fmt.Printf("categorize page=%d seen=%d matched=%d assignments=%d\n", page, stats.MotionsSeen, stats.MotionsMatched, stats.Assignments)
	}

	return stats, nil
}

type motionText struct {
	MotionKey    string
	Title        *string
	Subject      *string
	BulletPoints []string
}

var askBullet = regexp.MustCompile(`(?i)^\s*(verzoekt|vraagt|draagt|roept|geeft|verzoeken|vragen|dragen|roepen|geven)\b`)

// match splits a motion into what it asks (title and requests) and why (the
// considerations). Kamer motions have no text here: title and subject.
func (motion motionText) match(matcher *Matcher) []string {
	if motion.BulletPoints == nil {
		return matcher.Match(motion.Title, motion.Subject)
	}
	core := []string{stringValue(motion.Title), stringValue(motion.Subject)}
	var context []string
	for _, bullet := range motion.BulletPoints {
		if askBullet.MatchString(bullet) {
			core = append(core, bullet)
		} else {
			context = append(context, bullet)
		}
	}
	return matcher.MatchMotion(strings.Join(core, " "), strings.Join(context, " "))
}

// loadUncategorizedMotions returns motions still to categorize. Council motion
// titles are a few words ("Geen woning te veel"), so withText also loads the
// motion text, and waits for it: a motion is only taken once its document has
// been fetched (or tried).
func loadUncategorizedMotions(ctx context.Context, pool *pgxpool.Pool, jurisdiction string, limit int, withText bool) ([]motionText, error) {
	rows, err := pool.Query(ctx, `
		SELECT motion_key, title, subject,
		       CASE WHEN $3 THEN ARRAY(SELECT jsonb_array_elements_text(COALESCE(bullet_points, '[]'::jsonb))) END
		FROM motions
		WHERE jurisdiction_key = $1
		  AND source_deleted = false
		  AND categorized_at IS NULL
		  AND (NOT $3 OR bullet_points IS NOT NULL OR document_synced_at IS NOT NULL)
		ORDER BY motion_key
		LIMIT $2
	`, jurisdiction, limit, withText)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	motions := []motionText{}
	for rows.Next() {
		var motion motionText
		if err := rows.Scan(&motion.MotionKey, &motion.Title, &motion.Subject, &motion.BulletPoints); err != nil {
			return nil, err
		}
		motions = append(motions, motion)
	}
	return motions, rows.Err()
}

func storeAssignments(ctx context.Context, pool *pgxpool.Pool, matcher *Matcher, motions []motionText) (int, int, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx)

	matched := 0
	assignments := 0
	batch := &pgx.Batch{}
	for _, motion := range motions {
		categoryKeys := motion.match(matcher)
		if len(categoryKeys) > 0 {
			matched++
		}
		for _, categoryKey := range categoryKeys {
			assignments++
			batch.Queue(`
				INSERT INTO motion_categories (motion_key, category_key)
				VALUES ($1, $2)
				ON CONFLICT (motion_key, category_key) DO NOTHING
			`, motion.MotionKey, categoryKey)
		}
		batch.Queue(`
			UPDATE motions
			SET categorized_at = now()
			WHERE motion_key = $1
		`, motion.MotionKey)
	}

	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return matched, assignments, nil
}

func clearAssignments(ctx context.Context, pool *pgxpool.Pool, jurisdiction string) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		DELETE FROM motion_categories
		USING motions
		WHERE motion_categories.motion_key = motions.motion_key
		  AND motions.jurisdiction_key = $1
	`, jurisdiction)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `
		UPDATE motions
		SET categorized_at = NULL
		WHERE jurisdiction_key = $1
	`, jurisdiction)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
