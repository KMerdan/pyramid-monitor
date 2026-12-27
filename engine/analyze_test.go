package engine_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/engine"
)

var start = time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC)

func window() engine.Window {
	return engine.Window{Start: "2026-02-02", End: "2026-02-03", AsOf: start.Add(48 * time.Hour), Zone: time.UTC}
}

func input(events ...engine.Observation) engine.Input {
	return engine.Input{Schema: engine.InputSchema, WorktreeID: "wt_alpha", Observations: events}
}

func event(id string, offset time.Duration) engine.Observation {
	return engine.Observation{Source: "ci", ID: id, Type: "run", Time: start.Add(offset)}
}

func TestBoundsAndCutoff(t *testing.T) {
	in := input(event("before", -1), event("start", 0), event("cutoff", time.Hour),
		event("later", time.Hour+1), event("last", 24*time.Hour-1), event("next", 24*time.Hour))
	for _, tc := range []struct {
		offset time.Duration
		want   int
	}{
		{-1, 0}, {0, 1}, {time.Hour, 2}, {24 * time.Hour, 4}, {48 * time.Hour, 4},
	} {
		w := window()
		w.AsOf = start.Add(tc.offset)
		out, err := engine.Analyze(in, w)
		if err != nil || out.EventCount != tc.want || out.CountsByType["run"] != tc.want {
			t.Fatalf("offset %v: got %+v, %v; want %d", tc.offset, out, err, tc.want)
		}
	}
}

func TestReplayAndIsolation(t *testing.T) {
	a := event("1", 0)
	b := a
	b.Source = "build"
	b.Type = "build.ready"
	retry := event("2", 0)
	old := event("old", -1)
	in := input(old, a, b, a, retry, old)
	want := engine.Result{Schema: engine.ResultSchema, WorktreeID: in.WorktreeID, AsOf: window().AsOf, TimeZone: "UTC",
		Start: start, End: start.Add(24 * time.Hour), EventCount: 3, CountsByType: map[string]int{"run": 2, "build.ready": 1}, DuplicateCount: 1}
	// A replay outside the requested interval does not inflate the report.
	for _, id := range []string{"wt_alpha", "wt_beta"} {
		in.WorktreeID = id
		want.WorktreeID = id
		out, err := engine.Analyze(in, window())
		if err != nil || !reflect.DeepEqual(out, want) {
			t.Fatalf("got %+v, %v; want %+v", out, err, want)
		}
		slices.Reverse(in.Observations)
	}
}

func TestConflictingReplay(t *testing.T) {
	original := event("1", 0)
	changed := original
	changed.Type = "other"
	for _, conflict := range []engine.Observation{changed, event("1", 1), event("1", -1)} {
		got, err := engine.Analyze(input(original, conflict), window())
		if err == nil || !strings.Contains(err.Error(), "conflicting replay") || !reflect.DeepEqual(got, engine.Result{}) {
			t.Fatalf("returned partial data for conflict: %+v %v", got, err)
		}
	}
}

func TestEmptyInput(t *testing.T) {
	in := input([]engine.Observation{}...)
	got, err := engine.Analyze(in, window())
	if err != nil || got.EventCount != 0 || got.CountsByType == nil || len(got.CountsByType) != 0 {
		t.Fatalf("empty batch: %+v %v", got, err)
	}
}

func TestInvalidInput(t *testing.T) {
	for name, change := range map[string]func(*engine.Input, *engine.Window){
		"version":        func(in *engine.Input, w *engine.Window) { in.Schema = "v2" },
		"path":           func(in *engine.Input, w *engine.Window) { in.WorktreeID = "/private/project" },
		"missing list":   func(in *engine.Input, w *engine.Window) { in.Observations = nil },
		"missing time":   func(in *engine.Input, w *engine.Window) { in.Observations[0].Time = time.Time{} },
		"blank source":   func(in *engine.Input, w *engine.Window) { in.Observations[0].Source = " " },
		"missing id":     func(in *engine.Input, w *engine.Window) { in.Observations[0].ID = "" },
		"long type":      func(in *engine.Input, w *engine.Window) { in.Observations[0].Type = strings.Repeat("a", 257) },
		"implicit zone":  func(in *engine.Input, w *engine.Window) { w.Zone = time.Local },
		"no zone":        func(in *engine.Input, w *engine.Window) { w.Zone = nil },
		"missing clock":  func(in *engine.Input, w *engine.Window) { w.AsOf = time.Time{} },
		"bad date":       func(in *engine.Input, w *engine.Window) { w.Start = "2026-02-29" },
		"missing end":    func(in *engine.Input, w *engine.Window) { w.End = "" },
		"empty interval": func(in *engine.Input, w *engine.Window) { w.End = w.Start },
		"reversed":       func(in *engine.Input, w *engine.Window) { w.End = "2026-02-01" },
	} {
		t.Run(name, func(t *testing.T) {
			in, w := input(event("1", 0)), window()
			change(&in, &w)
			if _, err := engine.Analyze(in, w); err == nil {
				t.Fatal("invalid input accepted")
			}
		})
	}
}

func TestConcurrentReadOnlyInput(t *testing.T) {
	in := input(event("1", 0), event("2", 1))
	for range 8 {
		t.Run("same batch", func(t *testing.T) {
			t.Parallel()
			out, err := engine.Analyze(in, window())
			if err != nil || out.CountsByType["run"] != 2 {
				t.Fatalf("got %+v, %v", out, err)
			}
			out.CountsByType["run"] = 0
		})
	}
}
