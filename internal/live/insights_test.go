package live

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/engine/quality"
	"github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/protocol/insights"
)

func TestSnapshotDetailPreservesEvidenceBoundaries(t *testing.T) {
	p := pyramid.Snapshot{WorktreeID: "private-id", Lifecycle: "active", Context: pyramid.Context{PlanID: "PLAN-001", PlanRevision: 2, GraphVersion: 9},
		Progress: &pyramid.Progress{Executable: 7, Implemented: 6, Primary: 10, Verified: 3, WithCriteria: 4},
		Current:  pyramid.Readiness{Paused: []string{"TASK-01"}}, Continuations: []pyramid.Continuation{{Node: "TASK-01", SavedHandoff: true, SavedCheckpoint: true}},
		Observations: []pyramid.Observation{{Type: "pyramid.audit.pass", Time: time.Now(), Data: pyramid.Evidence{Subject: "private-sensitive"}}}}
	d := &insights.Details{}
	m := map[string]service.Metric{}
	describe(d, m, p, quality.Report{})
	if d.Action != "paused" || d.SavedTask != "TASK-01" || d.SourceCheck != "unknown" || d.Gate != "unavailable" || d.Audit != "passed" || d.Joint != "" || d.Owner != "" || d.SavedNext != "" || *m["declared"].Value != 4 {
		t.Fatal(d, m)
	}
	n := int64(100)
	ledger := usage.Report{BySession: map[string]usage.Summary{}, ByPhase: map[string]usage.Summary{"execute": {Estimated: &n}}}
	for i := range 18 {
		ledger.BySession[fmt.Sprint("private-session", i)] = usage.Summary{Measured: &n, Requests: 1}
	}
	describeUsage(d, ledger, false)
	if len(d.Series) != 17 || d.HiddenSessions != 2 || d.Series[0].Measured != nil || *d.Series[0].Estimated != 100 || *d.Series[1].Measured != 100 || d.Series[1].Label != "1" {
		t.Fatal(d.Series)
	}
	b, err := json.Marshal(d)
	must(t, err)
	if strings.Contains(string(b), "private") {
		t.Fatal("private label surfaced")
	}
}

func TestFrontierPrioritizesInterventionsAndNativeActionsOverLockedDependents(t *testing.T) {
	for _, tc := range []struct {
		holds, working, serial []string
		action, task, blocker  string
	}{
		{[]string{}, nil, []string{"TASK-3"}, "serial", "TASK-3", ""},
		{[]string{}, []string{"TASK-4"}, nil, "working", "TASK-4", ""},
		{[]string{"TASK-2"}, []string{"TASK-4"}, nil, "resolve", "TASK-2", "blocked"},
		{[]string{}, nil, nil, "resolve", "TASK-1", "prerequisite"},
		{nil, nil, nil, "resolve", "TASK-1", "blocked"},
	} {
		c := pyramid.Readiness{Outcome: "OUTCOME-010", Holds: tc.holds, Working: tc.working, Serial: tc.serial, Blocked: []string{"TASK-1", "TASK-2"}}
		d, m := &insights.Details{}, map[string]service.Metric{}
		describe(d, m, pyramid.Snapshot{Current: c}, quality.Report{})
		if !d.Valid() || d.Outcome != "OUTCOME-010" || d.Action != tc.action || d.Task != tc.task || d.Blocker != tc.blocker {
			t.Fatal(d)
		}
		if _, ok := m["holds"]; ok != (tc.holds != nil) {
			t.Fatal(m)
		}
	}
}

func TestFrontierUsesOnlySelectedTaskConflicts(t *testing.T) {
	conflicts := [][]string{{"TASK-2", "TASK-3"}, {"TASK-1", "TASK-4"}}
	for _, tc := range []struct {
		current          pyramid.Readiness
		blocker, related string
	}{
		{pyramid.Readiness{Working: []string{"TASK-9"}, Conflicts: conflicts}, "", ""},
		{pyramid.Readiness{Serial: []string{"TASK-1"}, Conflicts: conflicts}, "conflict", "TASK-4"},
		{pyramid.Readiness{Serial: []string{"TASK-4"}, Conflicts: conflicts}, "conflict", "TASK-1"},
		{pyramid.Readiness{Blocked: []string{"TASK-1"}, Conflicts: conflicts}, "blocked", ""},
	} {
		d, m := &insights.Details{}, map[string]service.Metric{}
		describe(d, m, pyramid.Snapshot{Current: tc.current}, quality.Report{})
		if !d.Valid() || d.Blocker != tc.blocker || d.Related != tc.related || *m["conflicts"].Value != 2 {
			t.Fatalf("unexpected blocker for %s: %+v", d.Task, d)
		}
	}
}

func TestPausedTaskRequiresMatchingCheckedHandoff(t *testing.T) {
	for _, tc := range []struct {
		node, check    string
		handoff        bool
		action, source string
	}{
		{"TASK-1", "unknown", true, "paused", "unknown"},
		{"TASK-1", "stale", true, "paused", "stale"},
		{"TASK-1", "current", false, "paused", "current"},
		{"TASK-2", "current", true, "paused", "current"},
		{"TASK-1", "current", true, "resume", "current"},
	} {
		p := pyramid.Snapshot{Current: pyramid.Readiness{Paused: []string{"TASK-1"}}, Continuations: []pyramid.Continuation{
			{Node: "TASK-9", SavedCheckpoint: true, SourceComparison: "current"},
			{Node: tc.node, SavedCheckpoint: true, SavedHandoff: tc.handoff, SourceComparison: tc.check},
		}}
		d := &insights.Details{}
		describe(d, map[string]service.Metric{}, p, quality.Report{})
		if !d.Valid() || d.Action != tc.action || d.Task != "TASK-1" || d.SourceCheck != tc.source {
			t.Fatalf("unexpected continuation for %+v: %+v", tc, d)
		}
	}
}

func TestRoleOutcomeGapAndUndecidedSurviveUsageMerge(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := quality.Current{Scope: quality.Scope{Worktree: "w", Plan: "p", Context: "c", Revision: 1, Version: 4}, At: at}
	event := func(version int, kind, role, result string) quality.Event {
		return quality.Event{Reference: quality.Reference{Worktree: "w", Plan: "p", Context: "c", ID: fmt.Sprint(version),
			Revision: 1, Version: version, OccurredAt: at, ObservedAt: at}, Kind: kind, Role: role, Result: result}
	}
	q, err := quality.Analyze(c, []quality.Event{
		event(1, "agent.attempt", "planner", "pending"),
		event(3, "agent.attempt", "auditor", "failed"),
		event(4, "audit.pass", "", ""),
	})
	must(t, err)
	d := &insights.Details{}
	describe(d, map[string]service.Metric{}, pyramid.Snapshot{}, q)
	n := int64(12)
	describeUsage(d, usage.Report{ByRole: map[string]usage.Summary{
		"planner": {Measured: &n}, "auditor": {Measured: &n}, "check": {Measured: &n},
	}}, false)
	if !d.Valid() || len(d.Series) != 3 {
		t.Fatal(d.Series)
	}
	p, a, check := d.Series[0], d.Series[1], d.Series[2]
	if p.Label != "planner" || !p.Partial || *p.Attempts != 1 || *p.Omitted != 1 || p.Samples != nil || p.Successes != nil || *p.Measured != 12 {
		t.Fatalf("pending attempt published an outcome or lost a gap: %+v", p)
	}
	if a.Label != "auditor" || !a.Partial || *a.Attempts != 1 || *a.Samples != 1 || *a.Successes != 0 || *a.Measured != 12 {
		t.Fatalf("observed zero lost: %+v", a)
	}
	if check.Label != "check" || check.Partial || check.Attempts != nil || check.Samples != nil {
		t.Fatalf("invented role or outcome: %+v", check)
	}
}

func TestPublishedAuditIsHistoryAcrossGaps(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := pyramid.Snapshot{WorktreeID: "w", Lifecycle: "active", Context: pyramid.Context{PlanID: "CUSTOMER-123", ContextID: "c", PlanRevision: 1, GraphVersion: 9}}
	for _, version := range []int{1, 3, 4, 5, 6, 7, 8, 9} {
		context := p.Context
		context.GraphVersion = version
		kind := "pyramid.task.taken"
		if version == 1 {
			kind = "pyramid.audit.fail"
		} else if version == 3 {
			kind = "pyramid.audit.pass"
		}
		p.Observations = append(p.Observations, pyramid.Observation{
			Source: "pyramid.core", Schema: "monitor-observation-v1", WorktreeID: "w",
			Provenance: pyramid.Provenance{Basis: "published", Adapter: "pyramid"}, Type: kind, ID: fmt.Sprint(version),
			Pyramid: context, Time: at, ObservedAt: at, Freshness: "current", Data: pyramid.Evidence{Subject: "PRIVATE-200"},
		})
	}
	v := sample{native: p, observed: at}
	must(t, v.prepare(t.Context(), p.WorktreeID))
	d := v.insights
	if !d.Valid() || d.Audit != "passed" || d.Gate != "unavailable" || d.Joint != "" || len(d.Events) != 5 ||
		*v.metrics["missing_versions"].Value != 1 || v.metrics["passed"].State != "partial" || v.metrics["current_proof"].Value != nil {
		t.Fatalf("misrepresented incomplete history: %+v", d)
	}
	body, err := json.Marshal(d)
	must(t, err)
	if strings.Contains(string(body), "CUSTOMER") || strings.Contains(string(body), "PRIVATE") ||
		d.Plan == alias("another", p.Context.PlanID) || d.Events[0].Task != alias("w", "PRIVATE-200") {
		t.Fatal("unexpected display alias")
	}
	for _, s := range d.Series {
		if s.Dimension == "role" {
			t.Fatal("audit implied an agent invocation")
		}
	}
}
