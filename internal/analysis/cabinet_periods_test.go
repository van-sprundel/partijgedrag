package analysis

import (
	"testing"
	"time"
)

func TestSelectCabinetPeriod(t *testing.T) {
	periods := []CabinetPeriod{{PeriodKey: "jetten-i"}, {PeriodKey: "schoof-i"}}
	for key, want := range map[string]string{"": "jetten-i", "schoof-i": "schoof-i"} {
		if got, err := SelectCabinetPeriod(periods, key); err != nil || got.PeriodKey != want {
			t.Errorf("SelectCabinetPeriod(%q) = %q, %v", key, got.PeriodKey, err)
		}
	}
	if _, err := SelectCabinetPeriod(periods, "rutte-iv"); !IsNotFound(err) {
		t.Errorf("unknown period err = %v", err)
	}
	if _, err := SelectCabinetPeriod(nil, ""); !IsNotFound(err) {
		t.Errorf("no periods err = %v", err)
	}
}

func TestWindowEnd(t *testing.T) {
	day := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	if got := (Window{PeriodKey: "custom", To: &day}).End(); !got.Equal(day.AddDate(0, 0, 1)) {
		t.Errorf("custom end = %v, want the day after", got)
	}
	if got := (Window{PeriodKey: "jetten-i", To: &day}).End(); !got.Equal(day) {
		t.Errorf("period end = %v, want unchanged", got)
	}
	if got := (Window{PeriodKey: "custom"}).End(); got != nil {
		t.Errorf("open custom end = %v", got)
	}
}
