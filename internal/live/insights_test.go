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
	if d.Action != "resume" || d.SavedTask != "TASK-01" || d.SourceCheck != "unknown" || d.Gate != "unavailable" || d.Audit != "passed" || d.Joint != "" || d.Owner != "" || d.SavedNext != "" || *m["declared"].Value != 4 {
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
