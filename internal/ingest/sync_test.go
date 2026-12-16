package ingest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func recordingStep(name string, ran *[]string, err error) step {
	return step{name: name, run: func(context.Context) error {
		*ran = append(*ran, name)
		return err
	}}
}

func TestRunStepsSkipsOnlyOptionalFailures(t *testing.T) {
	t.Parallel()
	var ran []string
	logos := recordingStep("party-logos", &ran, errors.New("logo 404"))
	logos.optional = true
	err := runSteps(t.Context(), []step{
		recordingStep("parties", &ran, nil),
		logos,
		recordingStep("motions", &ran, errors.New("odata down")),
		recordingStep("motion-votes", &ran, nil),
	})
	if err == nil || err.Error() != "motions: odata down" {
		t.Fatalf("err = %v", err)
	}
	if want := []string{"parties", "party-logos", "motions"}; !slices.Equal(ran, want) {
		t.Fatalf("ran %v, want %v", ran, want)
	}
}

func TestRunStepsStopsOnOptionalFailureWhenCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var ran []string
	logos := step{name: "party-logos", optional: true, run: func(context.Context) error {
		cancel()
		return context.Canceled
	}}
	err := runSteps(ctx, []step{logos, recordingStep("motions", &ran, nil)})
	if !errors.Is(err, context.Canceled) || len(ran) != 0 {
		t.Fatalf("err=%v ran=%v", err, ran)
	}
}

func TestSyncEachIsolatesSources(t *testing.T) {
	t.Parallel()
	var ran []string
	err := syncEach(t.Context(), []string{"limburg", " ", "hollandse-delta "}, func(source string) []step {
		var motionsErr error
		if source == "limburg" {
			motionsErr = errors.New("timeout")
		}
		return []step{
			recordingStep(source+"/motions", &ran, motionsErr),
			recordingStep(source+"/categorize", &ran, nil),
		}
	})
	if err == nil || !strings.Contains(err.Error(), "limburg limburg/motions: timeout") {
		t.Fatalf("err = %v", err)
	}
	if want := []string{"limburg/motions", "hollandse-delta/motions", "hollandse-delta/categorize"}; !slices.Equal(ran, want) {
		t.Fatalf("ran %v, want %v", ran, want)
	}
}

func TestTweedeKamerStepOrder(t *testing.T) {
	t.Parallel()
	names := func(sync TweedeKamerSync) []string {
		var out []string
		for _, s := range sync.steps(&changeWatch{}) {
			out = append(out, s.name)
		}
		return out
	}
	if got, want := names(TweedeKamerSync{}), []string{"parties", "party-logos", "motions", "motion-votes", "motion-documents", "categorize"}; !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	if got, want := names(TweedeKamerSync{SkipParties: true, SkipCategorize: true}), []string{"motions", "motion-votes", "motion-documents"}; !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	for _, s := range (TweedeKamerSync{}).steps(&changeWatch{}) {
		if s.optional != (s.name == "party-logos") {
			t.Errorf("step %s optional=%t", s.name, s.optional)
		}
	}
}

func TestEveryWaitsForThePreviousCall(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var calls, running atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		Every(ctx, time.Millisecond, time.Millisecond, func(context.Context) {
			if running.Add(1) > 1 {
				t.Error("overlapping calls")
			}
			time.Sleep(5 * time.Millisecond)
			running.Add(-1)
			if calls.Add(1) == 3 {
				cancel()
			}
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Every did not stop after cancel")
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d", calls.Load())
	}
}

func TestDataChangedFiresOnlyForChanges(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	fired := 0
	onChanged := func() { fired++ }
	addRun := func(changed int) {
		if _, err := pool.Exec(ctx, `INSERT INTO ingestion_runs(source_key,pipeline,status,records_changed,finished_at)
			VALUES ('tweedekamer-odata-v2','test','succeeded',$1,now())`, changed); err != nil {
			t.Fatal(err)
		}
	}

	addRun(5)
	watch := watchChanges(ctx, pool)
	addRun(0)
	watch.notify(ctx, onChanged)
	if fired != 0 {
		t.Fatal("fired without changes since the watch started")
	}
	addRun(2)
	watch.notify(ctx, onChanged)
	if fired != 1 {
		t.Fatalf("fired %d times after a changing run, want 1", fired)
	}
	watch = watchChanges(ctx, pool)
	watch.categorized = true
	watch.notify(ctx, onChanged)
	if fired != 2 {
		t.Fatalf("fired %d times after categorizing, want 2", fired)
	}
}
