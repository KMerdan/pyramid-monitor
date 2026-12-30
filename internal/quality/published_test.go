package quality

import (
	"strconv"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
)

func TestLegacyDoesNotTurnPreviousPassIntoProof(t *testing.T) {
	now := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	ctx := pyramid.Context{PlanID: "p", PlanRevision: 1, GraphVersion: 1, ContextID: "ctx"}
	snap := pyramid.Snapshot{Context: ctx, WorktreeID: "registration",
		Progress:      &pyramid.Progress{Primary: 4, Verified: 1, Executable: 3, Implemented: 2, WithCriteria: 3},
		Current:       pyramid.Readiness{Blocked: []string{"task"}},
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

// Each published fact keeps its own meaning. A missing one stays unknown.
func TestPublishedMeasurements(t *testing.T) {
	now := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	number := func(n uint64) *uint64 { return &n }
	base := pyramid.Snapshot{WorktreeID: "tree", Context: pyramid.Context{PlanID: "plan", PlanRevision: 1, GraphVersion: 1, ContextID: "ctx"},
		Current: pyramid.Readiness{Blocked: []string{"a", "b"}}}
	for name, test := range map[string]struct {
		change func(*pyramid.Snapshot)
		gate   string
		want   map[string]string // value, or state and reason
	}{
		"nothing reported": {func(*pyramid.Snapshot) {}, "unconfirmed", map[string]string{"blocked": "2", "coverage_required": "unavailable unsupported",
			"coverage_audit": "unavailable unsupported", "coverage_bp": "unavailable not_collected", "proofs_current": "unavailable unsupported"}},
		"a list was cut":                    {func(p *pyramid.Snapshot) { p.Omitted = map[string]*uint64{"blocked": number(5)} }, "unconfirmed", map[string]string{"blocked": "7"}},
		"nobody knows how many are blocked": {func(p *pyramid.Snapshot) { p.Omitted = map[string]*uint64{"blocked": nil} }, "unconfirmed", map[string]string{"blocked": "unavailable incomplete"}},
		"measured now, audit failed before": {func(p *pyramid.Snapshot) {
			p.Coverage = &pyramid.Coverage{Required: "required", Scope: "project", Minimum: 80, Reason: "passed", Covered: number(9), Total: number(10), Audit: "fail"}
		}, "passed", map[string]string{"coverage_required": "1", "threshold_bp": "8000", "coverage_bp": "9000", "covered_lines": "9", "total_lines": "10", "coverage_audit": "0"}},
		"audit passed before, sources changed": {func(p *pyramid.Snapshot) {
			p.Coverage = &pyramid.Coverage{Required: "required", Scope: "project", Minimum: 80, Reason: "stale", Audit: "pass"}
		}, "stale", map[string]string{"coverage_bp": "unavailable incomplete", "covered_lines": "unavailable incomplete", "coverage_audit": "1"}},
		"no requirement in the plan": {func(p *pyramid.Snapshot) { p.Coverage = &pyramid.Coverage{Required: "off", Reason: "off"} }, "disabled",
			map[string]string{"coverage_required": "0", "threshold_bp": "unavailable no_evidence", "coverage_bp": "unavailable no_evidence", "coverage_audit": "unavailable no_evidence"}},
		"all proofs listed": {func(p *pyramid.Snapshot) { p.Proofs = &pyramid.Proofs{Current: 1, Stale: 2, Missing: 1} }, "unconfirmed",
			map[string]string{"proofs_current": "1", "proofs_stale": "2", "proofs_missing": "1", "evidence_bp": "2500"}},
		"some proofs not listed": {func(p *pyramid.Snapshot) {
			p.Proofs, p.Omitted = &pyramid.Proofs{Current: 3}, map[string]*uint64{"proofs": number(4)}
		}, "unconfirmed", map[string]string{"proofs_current": "partial incomplete", "proofs_stale": "unavailable incomplete", "evidence_bp": "unavailable incomplete"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := base
			test.change(&p)
			r, err := Analyze(p, now)
			if err != nil {
				t.Fatal(err)
			}
			if r.CoverageGate != test.gate {
				t.Errorf("gate %q, want %q", r.CoverageGate, test.gate)
			}
			// None of this approves the present commit.
			if r.LinkedCommit != "" || r.Metrics["current_proof"].Value != nil || r.Metrics["released"].Value != nil {
				t.Error("a measurement became an approval")
			}
			for key, want := range test.want {
				m := r.Metrics[key]
				got := m.State + " " + m.Reason
				if m.State == "known" && m.Value != nil {
					got = strconv.FormatUint(*m.Value, 10)
				}
				if got != want {
					t.Errorf("%s is %q, want %q", key, got, want)
				}
			}
		})
	}
}
