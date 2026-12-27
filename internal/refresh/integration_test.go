//go:build integration

package refresh

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func TestNativeReconciliation(t *testing.T) {
	db, base := fixture(t)
	cfg := pyramid.Config{Root: filepath.Join(base, "project"), Runtime: os.Getenv("PYRAMID_TEST_RUNTIME"),
		Python: os.Getenv("PYRAMID_TEST_PYTHON"), CheckpointDir: filepath.Join(base, "checkpoints")}
	if !filepath.IsAbs(cfg.Runtime) || !filepath.IsAbs(cfg.Python) {
		t.Fatal("provide a trusted PYRAMID_TEST_RUNTIME and PYRAMID_TEST_PYTHON")
	}
	gated := filepath.Join(cfg.Root, "src", "operation-plan", "operation.json")
	put(t, gated, "{}")
	git(t, cfg.Root, "init", "-q", "--template=", "--initial-branch=main")
	git(t, cfg.Root, "add", "src")
	git(t, cfg.Root, "commit", "-qm", "synthetic")

	// Only the trusted CLI publishes changes to the disposable plan.
	cli := func(action string, args ...string) []byte {
		t.Helper()
		argv := []string{"-E", "-s", "-S", "-B", filepath.Join(cfg.Runtime, "scripts/pyramid.py"), action, "--project", cfg.Root}
		argv = append(argv, args...)
		cmd := exec.CommandContext(t.Context(), cfg.Python, append(argv, "--json")...)
		cmd.Dir = cfg.Runtime
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + base, "PYRAMID_CHECKPOINT_DIR=" + cfg.CheckpointDir,
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0", "PYRAMID_USAGE=off"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("fixture %s failed: %v", action, err)
		}
		return out
	}
	cli("create", "--mode", "greenfield", "--actor", "planner", "--plan", filepath.Join(cfg.Runtime, "assets", "example-harness-plan.json"))
	reg, err := db.Register(t.Context(), store.Project{Root: cfg.Root, Metadata: ".pyramid"})
	must(t, err)
	cfg.WorktreeID = reg.ID()
	inputs := Inputs{Runtime: cfg.Runtime, Python: cfg.Python, CheckpointDir: cfg.CheckpointDir, MeterDir: filepath.Join(base, "meter")}
	clock := time.Date(2026, 12, 27, 0, 0, 1, 0, time.UTC)
	native := func(ctx context.Context) (pyramid.Snapshot, error) {
		r, err := pyramid.Bind(ctx, cfg)
		if err != nil {
			return pyramid.Snapshot{}, err
		}
		return r.Read(ctx, clock)
	}
	type view struct {
		snap    pyramid.Snapshot
		changes Changes
	}
	var reads atomic.Int32
	attach := func(interval time.Duration) (*Scheduler[view], *Binding[view]) {
		s := pool[view](t, Config{Interval: interval, PollOnly: true})
		h, err := s.Add(reg, inputs, func(ctx context.Context, c Changes, prev *view) (view, error) {
			if prev != nil && !c.Pyramid() {
				return view{prev.snap, c}, nil
			}
			reads.Add(1)
			v, err := native(ctx)
			return view{v, c}, err
		})
		must(t, err)
		return s, h
	}
	s, h := attach(time.Hour)
	snap := get(t, h)
	if v := snap.Value.snap; v.Context.GraphVersion != 1 || len(v.Observations) != 1 || v.Observations[0].Type != "pyramid.plan.created" {
		t.Fatal("unexpected initial publication")
	}
	for range 1000 {
		h.Hint()
	}
	settled(t, s, 0)
	if got := get(t, h); got.Cursor != snap.Cursor || reads.Load() != 1 {
		t.Fatal("unchanged project repeated native read")
	}
	next := func() {
		t.Helper()
		wait(t, snap.Changed)
		snap = get(t, h)
		if snap.Stale {
			t.Fatal("unstable native publication")
		}
		t.Logf("native reads %d, graph %d, changes %+v", reads.Load(), snap.Value.snap.Context.GraphVersion, snap.Value.changes)
	}
	cli("take", "--actor", "fixture", "--node", "RESEARCH-101")
	h.Hint()
	next()
	working := snap.Value.snap
	if !snap.Value.changes.Events || working.Context.GraphVersion != 2 || len(working.Observations) != 2 ||
		working.Observations[1].Type != "pyramid.task.taken" || len(working.Continuations) != 1 || working.Continuations[0].SavedCheckpoint {
		t.Fatal("event or continuation not reconciled")
	}
	var detail struct{ Nodes []struct{ Guard string } }
	must(t, json.Unmarshal(cli("inspect", "--continuation", "RESEARCH-101"), &detail))
	delta := filepath.Join(base, "delta.json")
	put(t, delta, `{"summary":"fixture","recommended_first_action":"fixture"}`)
	cli("checkpoint", "--actor", "fixture", "--node", "RESEARCH-101", "--expected-guard", detail.Nodes[0].Guard, "--delta", delta)
	h.Hint()
	next()
	if v := snap.Value.snap; !snap.Value.changes.Checkpoint || v.Context != working.Context || !v.Continuations[0].SavedCheckpoint {
		t.Fatal("independent checkpoint missing")
	}
	s.Close()
	old := snap.Cursor
	put(t, gated, `{"n":1}`)
	_, h = attach(500 * time.Millisecond)
	snap = get(t, h)
	if snap.Cursor == old || reads.Load() != 4 {
		t.Fatal("reused a publication across restart")
	}
	put(t, gated, `{"n":2}`) // No hint and no graph publication.
	next()
	if v := snap.Value.snap; v.Context != working.Context || snap.Value.changes != (Changes{Source: true}) ||
		v.Continuations[0].SourceComparison != "unknown" || reads.Load() != 5 {
		t.Fatal("lost gated-source edit or incorrectly certified source freshness")
	}
	put(t, filepath.Join(inputs.MeterDir, "request"), "counter")
	next()
	if snap.Value.changes != (Changes{Meter: true}) || reads.Load() != 5 {
		t.Fatal("meter update repeated a Python read")
	}
	want, err := native(t.Context())
	must(t, err)
	if !reflect.DeepEqual(want, snap.Value.snap) {
		t.Fatal("recovered publication disagrees with independent read")
	}
}
