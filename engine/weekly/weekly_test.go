package weekly

import (
	"slices"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/KMerdan/pyramid-monitor/engine"
)

func instant(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

func workflow(id, kind, task string, at time.Time) Event {
	return Event{Observation: engine.Observation{Source: "pyramid.core", ID: id, Type: "pyramid." + kind, Time: at}, Plan: "a", Subject: task, Workflow: true}
}

func TestCivilWeeksAndInclusiveClock(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		start, end, a, b string
		hours            int
	}{
		{"2026-03-02", "2026-03-09", "2026-03-02T05:00:00Z", "2026-03-09T04:00:00Z", 167},
		{"2026-10-26", "2026-11-02", "2026-10-26T04:00:00Z", "2026-11-02T05:00:00Z", 169},
	} {
		first, last := instant(tc.a), instant(tc.b)
		events := []Event{
			workflow("previous", "task.implemented", "prior", first.Add(-time.Nanosecond)),
			workflow("at-midnight", "task.reopened", "prior", first),
			workflow("at-clock", "task.implemented", "prior", first.Add(time.Second)),
			workflow("before-end", "audit.fail", "gate", last.Add(-time.Nanosecond)),
			workflow("next", "audit.pass", "gate", last),
		}
		w := engine.Window{Start: tc.start, End: tc.end, Zone: loc, AsOf: last}
		r, err := Analyze("one", events, w)
		if err != nil || r.Start != first || r.End != last || r.End.Sub(r.Start) != time.Duration(tc.hours)*time.Hour ||
			r.Events != 3 || r.BeforeStart != 1 || r.Reworked != 1 || r.Delivered != 1 || r.Failed != 1 || r.Passed != 0 || r.BeforeHistory || r.CutShort {
			t.Fatalf("full week got %+v, %v", r, err)
		}
		t.Logf("%s through %s, %dh, 1 prior and 3 selected occurrences", tc.start, tc.end, tc.hours)
		w.AsOf = first.Add(time.Second)
		r, err = Analyze("one", events, w)
		if err != nil || r.Events != 2 || r.Delivered != 1 || r.Failed != 0 || !r.CutShort {
			t.Fatalf("cutoff got %+v, %v", r, err)
		}
	}
}

func TestReplayAcrossPlansAndRevisions(t *testing.T) {
	at := instant("2026-01-06T00:00:00Z")
	create := func(id, kind string, v uint64) Event {
		e := workflow(id, kind, "task", at)
		e.Version = v
		return e
	}
	earlierPlan := create("old", "task.implemented", 1)
	earlierPlan.OutsideCurrent, earlierPlan.Plan = true, "old"
	first := create("1", "task.implemented", 1)
	events := []Event{earlierPlan, first, first, create("2", "task.reopened", 2), create("3", "task.implemented", 3),
		create("4", "task.reopened", 4), create("5", "plan.replanned", 5), create("6", "plan.restored", 6)}
	w := engine.Window{Start: "2026-01-05", End: "2026-01-12", Zone: time.UTC, AsOf: at.AddDate(0, 0, 7)}
	r, err := Analyze("one", events, w)
	if err != nil || r.Events != 7 || r.OutsideCurrent != 1 || r.Tasks != 2 || r.Delivered != 2 || r.Submissions != 3 ||
		r.Reopened != 2 || r.Reworked != 1 || r.Replans != 1 || r.Restores != 1 || !r.BeforeHistory {
		t.Fatalf("got %+v, %v", r, err)
	}
	slices.Reverse(events)
	if again, err := Analyze("one", events, w); err != nil || again != r {
		t.Fatal("reordering changed the result")
	}
	first.Subject = "conflict"
	if _, err := Analyze("one", append(events, first), w); err == nil {
		t.Fatal("accepted conflicting replay")
	}
}

func TestQuietAndMissingLinks(t *testing.T) {
	at := instant("2026-01-06T00:00:00Z")
	w := engine.Window{Start: "2026-01-05", End: "2026-01-12", Zone: time.UTC, AsOf: at.AddDate(0, 0, 7)}
	prior := workflow("prior", "plan.created", "", at.AddDate(0, 0, -3))
	r, err := Analyze("one", []Event{prior}, w)
	if err != nil || r.BeforeHistory || !r.HasWorkflow || r.Events != 0 || r.BeforeStart != 1 {
		t.Fatalf("quiet got %+v, %v", r, err)
	}
	r, err = Analyze("one", nil, w)
	if err != nil || r.HasWorkflow || !r.BeforeHistory || r.Events != 0 {
		t.Fatalf("empty got %+v, %v", r, err)
	}
	test := Event{Observation: engine.Observation{Source: "ci", ID: "1", Type: "ci.test.finished", Time: at}, Test: true, Outcome: "passed"}
	r, err = Analyze("one", []Event{prior, workflow("a", "task.reopened", "T", at), workflow("b", "task.implemented", "", at), test}, w)
	if err != nil || r.Unlinked != 1 || r.UnlinkedReopens != 1 || r.UnlinkedTests != 1 || r.TestAttempts != 0 || r.TestsPassed != 1 ||
		r.Reworked != 0 || r.Delivered != 0 || r.Submissions != 1 {
		t.Fatalf("links got %+v, %v", r, err)
	}
}

func TestThreeTestSourcesStayIndependent(t *testing.T) {
	at := instant("2026-01-06T00:00:00Z")
	w := engine.Window{Start: "2026-01-05", End: "2026-01-12", Zone: time.UTC, AsOf: at}
	core := workflow("event", "coverage.collected", "task", at)
	core.Summary = TestSummary{Run: "core", Attempt: 1, Passed: 5, Skipped: 1}
	ci := Event{Observation: engine.Observation{Source: "ci", ID: "case", Type: "ci.test.finished", Time: at}, Test: true, Outcome: "failed", Attempt: "test"}
	first := Event{Observation: engine.Observation{Source: "pyramid.tests", ID: "build.1", Type: "pyramid.test.summary", Time: at},
		Summary: TestSummary{Run: "build", Attempt: 1, Failed: 14}}
	retry := first
	retry.ID = "build.2"
	retry.Summary = TestSummary{Run: "build", Attempt: 2, Passed: 14}
	events := []Event{ci, retry, core, first, retry, core}
	r, err := Analyze("one", events, w)
	if err != nil || r.Events != 4 || r.TestsFailed != 1 || r.TestAttempts != 1 || r.TestsPassed+r.TestsSkipped != 0 ||
		r.CoreQA != (TestTotals{Attempts: 1, Runs: 1, Passed: 5, Skipped: 1}) ||
		r.MeasuredQA != (TestTotals{Attempts: 2, Runs: 1, Passed: 14}) || r.Passed+r.Failed+r.Pending != 0 {
		t.Fatalf("mixed CI, Core, independent tests or audits: %+v, %v", r, err)
	}
	slices.Reverse(events)
	if again, err := Analyze("one", events, w); err != nil || again != r {
		t.Fatal("order of reports with identical completion times changed the result")
	}
	tooLarge := core
	tooLarge.ID = "overflow"
	tooLarge.Summary = TestSummary{Run: "large", Attempt: 1, Passed: 1<<53 - 1}
	if _, err := Analyze("one", append(events, tooLarge), w); err == nil {
		t.Fatal("allowed a test count outside the v1 integer range")
	}
}
