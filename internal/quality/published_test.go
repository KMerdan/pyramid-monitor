package quality

import (
	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"testing"
	"time"
)

func TestLegacyDoesNotTurnPreviousPassIntoProof(t *testing.T) {
	now := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	ctx := pyramid.Context{PlanID: "p", PlanRevision: 1, GraphVersion: 1, ContextID: "ctx"}
	snap := pyramid.Snapshot{Context: ctx, WorktreeID: "registration",
		Progress:      &pyramid.Progress{Primary: 4, Verified: 1, Executable: 3, Implemented: 2, WithCriteria: 3},
		Current:       pyramid.Readiness{Blocked: []string{"task"}, CoverageGate: "unconfirmed"},
		RecordedGates: []pyramid.Gate{{ID: "old", Verification: "passed"}},
		Observations: []pyramid.Observation{{Schema: "monitor-observation-v1", ID: "event", Source: "pyramid.core", WorktreeID: "registration",
			Type: "pyramid.audit.pass", Pyramid: ctx, Time: now.Add(-time.Minute), ObservedAt: now, Provenance: pyramid.Provenance{Adapter: "pyramid", Basis: "published"},
			Data: pyramid.Evidence{Subject: "audit", Outcome: "passed", Phase: "audit"}}}}
	r, e := Analyze(snap, now)
	if e != nil {
		t.Fatal(e)
	}
	if *r.Metrics["passed"].Value != 1 || *r.Metrics["criteria_bp"].Value != 10000 || *r.Metrics["implemented"].Value != 2 || *r.Metrics["verified"].Value != 1 ||
		r.Metrics["current_proof"].Value != nil || r.CoverageGate != "unconfirmed" || r.Metrics["attempts.auditor"].Value != nil {
		t.Fatal("history leaked into authority")
	}
	snap.Observations[0].Source = "foreign"
	if _, e := Analyze(snap, now); e == nil {
		t.Fatal("foreign source accepted")
	}
}

func TestMissingHistoryAndEmptyPopulation(t *testing.T) {
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	snapshot := pyramid.Snapshot{WorktreeID: "tree", Context: pyramid.Context{PlanID: "plan", PlanRevision: 1, GraphVersion: 1, ContextID: "ctx"}}
	missing, err := Analyze(snapshot, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := missing.Metrics["failed"]; present {
		t.Fatal("invented a count for uncollected history")
	}
	snapshot.Observations = []pyramid.Observation{}
	empty, err := Analyze(snapshot, clock)
	if err != nil {
		t.Fatal(err)
	}
	m := empty.Metrics["failed"]
	if m.State != "known" || m.Value == nil || *m.Value != 0 || len(m.References) != 1 || !m.References[0].ObservedAt.Equal(clock) {
		t.Fatalf("empty history lost measured zero %+v", m)
	}
}
