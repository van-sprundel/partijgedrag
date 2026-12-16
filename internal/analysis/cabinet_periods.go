package analysis

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/cache"
	"partijgedrag/internal/politics"
)

type CabinetPeriod struct {
	PeriodKey    string
	Jurisdiction string
	Name         string
	StartedOn    time.Time
	EndedOn      *time.Time
	Parties      []string
}

func LoadCabinetPeriods(ctx context.Context, pool *pgxpool.Pool, jurisdiction string) ([]CabinetPeriod, error) {
	if jurisdiction == "" {
		jurisdiction = "nl-tweede-kamer"
	}

	cacheKey := "analysis:cabinet_periods:" + jurisdiction
	if cached, ok := cache.Global().Get(cacheKey); ok {
		return copyCabinetPeriods(cached.([]CabinetPeriod)), nil
	}

	rows, err := pool.Query(ctx, `
		SELECT period_key,
		       jurisdiction_key,
		       name,
		       started_on,
		       ended_on,
		       parties
		FROM cabinet_periods
		WHERE jurisdiction_key = $1
		ORDER BY started_on DESC
	`, jurisdiction)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	periods := []CabinetPeriod{}
	for rows.Next() {
		var period CabinetPeriod
		if err := rows.Scan(&period.PeriodKey, &period.Jurisdiction, &period.Name, &period.StartedOn, &period.EndedOn, &period.Parties); err != nil {
			return nil, err
		}
		periods = append(periods, period.localDates())
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	cache.Global().Set(cacheKey, copyCabinetPeriods(periods))
	return periods, nil
}

func copyCabinetPeriods(src []CabinetPeriod) []CabinetPeriod {
	if src == nil {
		return nil
	}
	dst := make([]CabinetPeriod, len(src))
	copy(dst, src)
	return dst
}

func LoadCabinetPeriod(ctx context.Context, pool *pgxpool.Pool, jurisdiction string, periodKey string) (CabinetPeriod, error) {
	if jurisdiction == "" {
		jurisdiction = "nl-tweede-kamer"
	}

	var period CabinetPeriod
	err := pool.QueryRow(ctx, `
		SELECT period_key,
		       jurisdiction_key,
		       name,
		       started_on,
		       ended_on,
		       parties
		FROM cabinet_periods
		WHERE jurisdiction_key = $1
		  AND period_key = $2
	`, jurisdiction, periodKey).Scan(&period.PeriodKey, &period.Jurisdiction, &period.Name, &period.StartedOn, &period.EndedOn, &period.Parties)
	return period.localDates(), err
}

func (period CabinetPeriod) localDates() CabinetPeriod {
	period.StartedOn = politics.Midnight(period.StartedOn)
	if period.EndedOn != nil {
		end := politics.Midnight(*period.EndedOn)
		period.EndedOn = &end
	}
	return period
}

func IsNotFound(err error) bool {
	return err == pgx.ErrNoRows
}

// SelectCabinetPeriod picks periodKey from periods, or the latest when it is empty.
func SelectCabinetPeriod(periods []CabinetPeriod, periodKey string) (CabinetPeriod, error) {
	for _, period := range periods {
		if periodKey == "" || period.PeriodKey == periodKey {
			return period, nil
		}
	}
	return CabinetPeriod{}, pgx.ErrNoRows
}

func LoadSelectedCabinetPeriod(ctx context.Context, pool *pgxpool.Pool, jurisdiction, periodKey string) (CabinetPeriod, error) {
	periods, err := LoadCabinetPeriods(ctx, pool, jurisdiction)
	if err != nil {
		return CabinetPeriod{}, err
	}
	return SelectCabinetPeriod(periods, periodKey)
}

// Window is the range of proposal dates an analysis covers.
type Window struct {
	PeriodKey string
	From      *time.Time
	To        *time.Time
}

// End is the exclusive upper bound: a custom range includes its last day.
func (window Window) End() *time.Time {
	if window.PeriodKey == "custom" && window.To != nil {
		end := window.To.AddDate(0, 0, 1)
		return &end
	}
	return window.To
}

// ResolveWindow returns the cabinet period periodKey (the latest when empty),
// or for "custom" the given days.
func ResolveWindow(ctx context.Context, pool *pgxpool.Pool, jurisdiction, periodKey string, from, to *time.Time) (Window, error) {
	if periodKey == "custom" {
		return Window{PeriodKey: periodKey, From: from, To: to}, nil
	}
	period, err := LoadSelectedCabinetPeriod(ctx, pool, jurisdiction, periodKey)
	if err != nil {
		return Window{}, err
	}
	return Window{PeriodKey: period.PeriodKey, From: &period.StartedOn, To: period.EndedOn}, nil
}
