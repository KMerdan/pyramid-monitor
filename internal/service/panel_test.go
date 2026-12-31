package service

import (
	"context"
	"encoding/json"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/protocol"
	"github.com/KMerdan/pyramid-monitor/protocol/insights"
	"github.com/KMerdan/pyramid-monitor/protocol/plan"
	"strings"
	"testing"
)

type testPanelSource struct {
	*testSource
	display *plan.Details
}

func (s *testPanelSource) Snapshot(ctx context.Context, r *store.Registration) (Snapshot, error) {
	v, e := s.testSource.Snapshot(ctx, r)
	v.Panel = s.display
	v.Measurements = &plan.Measurements{History: []plan.Round{{Task: "TASK-1", Round: 1, Counts: plan.Counts{Passed: 4}}}}
	return v, e
}
func (s *testPanelSource) Inspect(_ context.Context, _ *store.Registration, after, selection string) (plan.Inspection, error) {
	if after != "current" || selection != "node:TASK-1" {
		return plan.Inspection{}, store.ErrCursor
	}
	return plan.Inspection{Definition: &s.display.Nodes[0]}, nil
}
func TestPlanNegotiationScopeAndSize(t *testing.T) {
	f := newFixture(t)
	f.src.details = &insights.Details{Plan: "PLAN-1"}
	view := &plan.Details{Title: "local", Nodes: []plan.Node{{ID: "TASK-1", Title: "task", Criteria: []string{strings.Repeat("x", protocol.MaxBody)}}}}
	f.provider = &testPanelSource{f.src, view}
	f.start(t, f.a)
	id := f.a.ID()
	legacy := f.dial(t)
	rpc(t, legacy, "hello", map[string]any{"major": 1, "minor": 0})
	explicit := map[string]any{"worktree_id": id, "details": true}
	wantFault(t, rpc(t, legacy, "snapshot", explicit), invalidParams)
	c := f.hello(t)
	get := func(p map[string]any) object { return decode(rpc(t, c, "snapshot", p)["result"]) }
	if body := get(map[string]any{"worktree_id": id}); body["plan"] != nil || body.str("kind") != "snapshot" {
		t.Fatal("unsolicited display fields")
	}
	var planView plan.Details
	if err := json.Unmarshal(get(explicit)["plan"], &planView); err != nil || planView.Measurements != nil || len(planView.Nodes) != 1 || planView.Nodes[0].Counts[0] != 1 || len(view.Nodes[0].Criteria) != 1 {
		t.Fatal("bad compact view", err)
	}
	withReports := map[string]any{"worktree_id": id, "details": true, "measurements": true}
	wantFault(t, rpc(t, c, "snapshot", map[string]any{"worktree_id": id, "measurements": true}), invalidParams)
	if err := json.Unmarshal(get(withReports)["plan"], &planView); err != nil || planView.Measurements == nil || len(planView.Measurements.History) != 1 || planView.Measurements.History[0].Passed != 4 || view.Measurements != nil {
		t.Fatal("missing or shared measurements", err)
	}
	f.src.stale.Store(true)
	if body := get(withReports); body["plan"] != nil || body.str("freshness") != "stale" {
		t.Fatal("stale data")
	}
	f.src.stale.Store(false)
	bad := map[string]any{"worktree_id": id, "selection": "node:TASK-1", "after": "old"}
	wantFault(t, rpc(t, c, "inspect", bad), expired)
	bad["worktree_id"] = f.b.ID()
	wantFault(t, rpc(t, c, "inspect", bad), denied)
}
