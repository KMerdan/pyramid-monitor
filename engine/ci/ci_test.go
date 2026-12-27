package ci_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/engine"
	"github.com/KMerdan/pyramid-monitor/engine/ci"
)

func TestReplaysFollowAttemptWindow(t *testing.T) {
	h, err := ci.New("project")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC)
	for i, at := range []time.Time{start.Add(-time.Second), start, start.Add(time.Hour), start.Add(24 * time.Hour)} {
		s := ci.Scope{Worktree: "project", Run: "run", Attempt: strconv.Itoa(i), At: at, ObservedAt: at.Add(time.Hour)}
		// One, two, three and four replays respectively, including an empty suite.
		rows := []ci.Observation{s.Case([]string{"case"}, "passed")}
		if i == 2 {
			rows = nil
		}
		for range i + 2 {
			if err := h.Add(s, rows); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, test := range []struct {
		cutoff            time.Time
		attempts, replays int
	}{
		{start.Add(-time.Second), 0, 0},
		{start, 1, 2},
		{start.Add(time.Hour), 2, 5},
		{start.Add(48 * time.Hour), 2, 5},
	} {
		report, err := h.Analyze(engine.Window{Start: "2026-03-08", End: "2026-03-09", Zone: time.UTC, AsOf: test.cutoff})
		if err != nil {
			t.Fatal(err)
		}
		if len(report.History) != test.attempts || report.Replays != test.replays {
			t.Fatalf("cutoff %v: got %d attempts and %d replays, want %d and %d", test.cutoff, len(report.History), report.Replays, test.attempts, test.replays)
		}
	}
}
