package quality

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func candidate() Current {
	s := Scope{Worktree: "alpha", Plan: "p", BranchKey: "branch", Context: "ctx", Commit: strings.Repeat("f", 40), Revision: 2, Version: 30}
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	released := false
	return Current{Scope: s, At: now, Blocked: ptr(1),
		Progress: &Progress{Implemented: Fraction{2, 3}, Verified: Fraction{1, 4}}, Criteria: &Fraction{2, 3},
		Evidence: &Evidence{Scope: s, ID: "cov", At: now.Add(-time.Second), SourceCurrent: true, Coverage: &Fraction{87, 100}, Gate: "failed", Released: &released}}
}
func item(c Current, id int, kind, subject string) Event {
	return Event{Reference: Reference{Worktree: c.Worktree, Plan: c.Plan, Context: fmt.Sprintf("ctx%d", id), ID: fmt.Sprintf("event-%d", id), Revision: 2, Version: id, OccurredAt: c.At.Add(time.Duration(id-40) * time.Second), ObservedAt: c.At}, Kind: kind, Subject: subject}
}
func analyze(t *testing.T, c Current, events []Event) Report {
	t.Helper()
	r, err := Analyze(c, events)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func want(t *testing.T, r Report, values map[string]uint64) {
	t.Helper()
	for name, v := range values {
		m := r.Metrics[name]
		if m.Value == nil || *m.Value != v || m.State == "unavailable" || len(m.References) == 0 {
			t.Errorf("%s want %d got %+v", name, v, m)
		}
		for _, ref := range m.References {
			if ref.Worktree != r.Scope.Worktree || ref.Plan != r.Scope.Plan || ref.ObservedAt.IsZero() {
				t.Errorf("missing provenance for %s", name)
			}
		}
	}
}
func unknowns(t *testing.T, r Report, names ...string) {
	t.Helper()
	for _, name := range names {
		m := r.Metrics[name]
		if m.State != "unavailable" || m.Value != nil || m.Reason == "" {
			t.Errorf("missing %s %+v", name, m)
		}
	}
}
func TestHandCountedHistoryAndCurrentProof(t *testing.T) {
	c := candidate()
	c.Version, c.Context = 6, "ctx6"
	c.Evidence.Scope = c.Scope
	events := []Event{
		item(c, 1, "task.implemented", "a"), item(c, 2, "audit.pending", "a"),
		item(c, 3, "audit.fail", "a"), item(c, 4, "task.reopened", "a"),
		item(c, 5, "task.implemented", "a"), item(c, 6, "audit.pass", "a"),
	}
	r := analyze(t, c, events)
	want(t, r, map[string]uint64{"implemented": 2, "verified": 1, "released": 0, "submissions": 2, "reopened": 1, "rework_bp": 10000,
		"first_pass_bp": 0, "pending": 1, "passed": 1, "failed": 1, "blocked": 1, "coverage_bp": 8700, "criteria_bp": 6666, "verification_bp": 2500})
	f := r.Metrics["first_pass_bp"]
	if f.State != "known" || f.Samples != 1 || f.Omitted != 2 || *f.Denominator != 1 || *f.Numerator != 0 || f.References[0].ID != "event-3" || r.LinkedCommit != c.Commit || r.CoverageGate != "failed" {
		t.Fatal(r)
	}
	slices.Reverse(events)
	again := analyze(t, c, append(events, events[0]))
	if !reflect.DeepEqual(r, again) {
		t.Fatal("replay did not round-trip")
	}
	for _, change := range []func(*Current){
		func(c *Current) { c.BranchKey = "next" },
		func(c *Current) { c.Context = "restored" },
		func(c *Current) { c.Evidence.SourceCurrent = false },
		func(c *Current) { c.Commit = "" },
		func(c *Current) { c.Commit = strings.Repeat("1", 40) },
		func(c *Current) { c.Version++ },
	} {
		edit := candidate()
		change(&edit)
		after := analyze(t, edit, events)
		if after.LinkedCommit != "" || after.CoverageGate != "unconfirmed" {
			t.Fatal("old proof survived")
		}
		unknowns(t, after, "released", "coverage_bp", "current_proof", "linked_revision")
		want(t, after, map[string]uint64{"passed": 1, "failed": 1, "reopened": 1})
	}
}
func TestUnknownsRolesAndIndependentClocks(t *testing.T) {
	c := candidate()
	c.Version, c.Context = 16, "ctx16"
	c.Criteria = &Fraction{}
	c.Evidence = nil
	c.Progress = nil
	events := []Event{
		item(c, 1, "task.taken", "a"), item(c, 2, "task.taken", "b"),
		item(c, 3, "task.paused", "a"), item(c, 4, "task.at-risk", "b"),
		item(c, 5, "task.implemented", "b"),
		item(c, 6, "task.resumed", "a"), item(c, 7, "task.implemented", "a"),
		item(c, 8, "task.taken", "z"), item(c, 9, "task.paused", "z"),
	}
	// 1–5 inclusive of overlap, then 6–7. Cross-revision work stays out.
	for i := 0; i <= 7; i++ {
		events[i].Revision = 1
	}
	for i, role := range []string{"planner", "executor", "tester", "advisor", "auditor", "unknown"} {
		event := item(c, 10+i, "agent.attempt", "a")
		event.Role = role
		event.Result = "passed"
		event.ModelMillis = ptr(100)
		events = append(events, event)
	}
	events[10].Result = "pending"
	events[11].ModelMillis = nil
	automatic := item(c, 16, "audit.pending", "a")
	automatic.Automated = true
	events = append(events, automatic)
	r := analyze(t, c, events)
	want(t, r, map[string]uint64{"wall_ms": 5000, "model_ms": 500, "attempts.planner": 1, "attempts.executor": 1, "attempts.tester": 1,
		"attempts.advisor": 1, "attempts.auditor": 1, "success_bp.auditor": 10000, "automated_checks": 1, "unmapped_agents": 1})
	if r.Metrics["model_ms"].Omitted != 1 || r.Metrics["wall_ms"].Omitted != 1 || r.Metrics["success_bp.executor"].Omitted != 1 {
		t.Fatal(r.Metrics)
	}
	unknowns(t, r, "verified", "implemented", "released", "first_pass_bp", "criteria_bp", "coverage_bp", "success_bp.executor")
	empty := analyze(t, c, []Event{automatic})
	unknowns(t, empty, "wall_ms", "model_ms", "attempts.auditor", "rework_bp")
}
func TestScopeConflictAndExclusions(t *testing.T) {
	c := candidate()
	a := item(c, 1, "audit.pass", "a")
	b := item(c, 2, "audit.fail", "b")
	x := item(c, 3, "audit.fail", "")
	r := analyze(t, c, []Event{a, b, x})
	want(t, r, map[string]uint64{"first_pass_bp": 5000, "failed": 2})
	if r.Metrics["first_pass_bp"].State != "partial" || r.Metrics["first_pass_bp"].Omitted != 1 {
		t.Fatal(r)
	}
	for _, mutate := range []func(*Event){
		func(e *Event) { e.Worktree = "beta" }, func(e *Event) { e.Plan = "foreign" }, func(e *Event) { e.Version = 1 }, func(e *Event) { e.ID = a.ID },
		func(e *Event) { e.Revision = 1 }, func(e *Event) { e.ObservedAt = c.At.Add(time.Hour) },
	} {
		bad := b
		mutate(&bad)
		if _, err := Analyze(c, []Event{a, bad}); err == nil {
			t.Fatal("mixed evidence accepted")
		}
	}
	c.Criteria = &Fraction{9, 8}
	if _, err := Analyze(c, nil); err == nil {
		t.Fatal("invalid denominator")
	}
}

func TestWallTimeRoundsAfterUnion(t *testing.T) {
	c := candidate()
	c.Version, c.Context = 5, "ctx5"
	c.Evidence = nil
	for _, tc := range []struct {
		microseconds []int
		want         uint64
	}{
		{[]int{900, 1100, 1900, 2100}, 0}, // Two 200 µs spans crossing millisecond boundaries.
		{[]int{100, 800, 1100, 1800}, 1},  // Two 700 µs spans inside separate milliseconds.
		{[]int{0, 800, 600, 900}, 0},      // Overlap contributes only once.
	} {
		events := []Event{
			item(c, 1, "task.taken", "a"), item(c, 2, "task.paused", "a"),
			item(c, 3, "task.taken", "b"), item(c, 4, "task.release", "b"),
			item(c, 5, "task.taken", ""),
		}
		for i, us := range tc.microseconds {
			events[i].OccurredAt = c.At.Add(-time.Second + time.Duration(us)*time.Microsecond)
		}
		events[4].OccurredAt = c.At
		r := analyze(t, c, events)
		want(t, r, map[string]uint64{"wall_ms": tc.want})
		wall := r.Metrics["wall_ms"]
		if wall.State != "partial" || wall.Omitted != 1 || wall.Samples != 2 || r.MissingVersions != 0 {
			t.Fatalf("lost unbound transition %+v", wall)
		}
	}
}

func TestIncompletePublicationCannotProveFirstReviewOrElapsedTime(t *testing.T) {
	c := candidate()
	c.Version, c.Context = 5, "ctx5"
	c.Evidence.Scope = c.Scope
	events := []Event{item(c, 1, "plan.created", ""), item(c, 2, "task.taken", "a"),
		item(c, 4, "task.paused", "a"), item(c, 5, "audit.pass", "a")}
	r := analyze(t, c, events)
	unknowns(t, r, "first_pass_bp", "wall_ms", "failed")
	want(t, r, map[string]uint64{"passed": 1, "implemented": 2, "coverage_bp": 8700})
	if r.MissingVersions != 1 || r.Metrics["first_pass_bp"].Omitted != 1 ||
		r.Metrics["passed"].State != "partial" || r.Metrics["failed"].Reason != "incomplete" ||
		r.Metrics["implemented"].State != "known" || r.Metrics["coverage_bp"].State != "known" {
		t.Fatal("gap mishandled", r)
	}
	// Recover the missing fail out of order. The pass is now a later review.
	events = append(events, item(c, 3, "audit.fail", "a"), events[0])
	recovered := analyze(t, c, events)
	want(t, recovered, map[string]uint64{"first_pass_bp": 0, "failed": 1, "wall_ms": 2000})
	if recovered.MissingVersions != 0 || recovered.Metrics["first_pass_bp"].State != "known" {
		t.Fatal("complete replay stayed partial", recovered)
	}
}

func TestGapRetainsProvenSamplesAndReclaimedLease(t *testing.T) {
	c := candidate()
	c.Version, c.Context = 7, "ctx7"
	c.Evidence = nil
	r := analyze(t, c, []Event{
		item(c, 1, "audit.pass", "a"), item(c, 2, "task.taken", "b"),
		item(c, 4, "task.reclaimed-expired", "b"), item(c, 5, "task.implemented", "b"),
		item(c, 6, "audit.fail", "b"), item(c, 7, "audit.pass", "c"),
	})
	want(t, r, map[string]uint64{"first_pass_bp": 10000, "wall_ms": 1000, "passed": 2, "failed": 1})
	first := r.Metrics["first_pass_bp"]
	if first.State != "partial" || first.Samples != 1 || first.Omitted != 2 ||
		first.References[0].ID != "event-1" || r.Metrics["wall_ms"].State != "partial" {
		t.Fatal("inferred decisions across a publication gap", r)
	}
}
