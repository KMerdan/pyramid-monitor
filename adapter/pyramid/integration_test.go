//go:build integration

package pyramid

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// Only the fixture builder can mutate this synthetic project. It runs in a
// disposable home with empty Git templates and all usage recording disabled.
func fixtureCLI(t *testing.T, cfg Config, command string, args ...string) []byte {
	t.Helper()
	argv := []string{"-E", "-s", "-S", "-B", filepath.Join(cfg.Runtime, "scripts/pyramid.py"), command, "--project", cfg.Root}
	argv = append(argv, args...)
	cmd := exec.CommandContext(t.Context(), cfg.Python, append(argv, "--json")...)
	cmd.Dir = cfg.Runtime
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + filepath.Dir(cfg.Root), "PYRAMID_CHECKPOINT_DIR=" + cfg.CheckpointDir,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0", "PYRAMID_USAGE=off"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture %s failed: %v", command, err)
	}
	return out
}

func completePublication(t *testing.T, view Snapshot) {
	t.Helper()
	if len(view.Observations) != view.Context.GraphVersion {
		t.Fatalf("native chain has %d observations for graph version %d", len(view.Observations), view.Context.GraphVersion)
	}
	for i, e := range view.Observations {
		if e.Pyramid.GraphVersion != i+1 {
			t.Fatalf("missing graph version %d", i+1)
		}
	}
}

func TestMeasureCLI(t *testing.T) {
	cfg := disposable(t)
	cfg.Runtime, cfg.Python = os.Getenv("PYRAMID_TEST_RUNTIME"), os.Getenv("PYRAMID_TEST_PYTHON")
	if !canonical(cfg.Runtime) || !filepath.IsAbs(cfg.Python) {
		t.Fatal("provide a trusted PYRAMID_TEST_RUNTIME and PYRAMID_TEST_PYTHON")
	}
	if _, err := os.Stat(filepath.Join(cfg.Runtime, "scripts/pyramid_measurements.py")); os.IsNotExist(err) {
		t.Skip("Core predates measurement imports")
	}
	cfg.Panel = true
	write(t, filepath.Join(cfg.Root, ".gitignore"), "/.pyramid/local-v1/\n")
	fixtureCLI(t, cfg, "create", "--mode", "greenfield", "--actor", "planner", "--plan", filepath.Join(cfg.Runtime, "assets/example-plan.json"))
	log := &trace{cfg: cfg, t: t}
	reader := log.reader()
	before := log.poll(reader, 4)
	junit, lcov := filepath.Join(cfg.Root, "results.xml"), filepath.Join(cfg.Root, "lines.info")
	write(t, junit, `<testsuite><testcase/><testcase><skipped/></testcase></testsuite>`)
	write(t, lcov, "SF:tracked\nDA:1,0\nend_of_record\n")
	fixtureCLI(t, cfg, "measure", "--run-id", "PRIVATE", "--task", "RESEARCH-101", "--completed-at", "2026-12-26T00:00:00Z", "--junit", junit, "--lcov", lcov)
	after := log.poll(reader, 4)
	if before.Context != after.Context || after.Tests != nil || len(after.Measurements) != 1 {
		t.Fatalf("unexpected publication or measurement status %q", after.MeasurementIssue)
	}
	m := after.Measurements[0]
	if m.RunID == "PRIVATE" || m.Task == "" || m.Tests == nil || *m.Tests != (MeasurementTests{"junit", 1, 0, 1}) ||
		m.Coverage == nil || m.Coverage.Total != 1 || m.Coverage.Covered != 0 || !slices.Equal(m.Coverage.Uncovered, []string{"tracked:1"}) {
		t.Fatal("Core and Monitor disagree on the imported report")
	}
	vitest := filepath.Join(cfg.Root, "retry.json")
	write(t, vitest, `{"numTotalTests":3,"numPassedTests":2,"numFailedTests":1,"numPendingTests":0}`)
	fixtureCLI(t, cfg, "measure", "--run-id", "PRIVATE", "--attempt", "2", "--task", "RESEARCH-101",
		"--completed-at", "2026-12-26T00:00:01Z", "--vitest", vitest)
	retry := log.poll(reader, 4)
	if retry.Context != before.Context || len(retry.Measurements) != 1 {
		t.Fatalf("retry changed publication or duplicated the run, status %q", retry.MeasurementIssue)
	}
	n := retry.Measurements[0]
	if n.RunID != m.RunID || n.Attempt != 2 || n.Coverage != nil || n.Tests == nil || *n.Tests != (MeasurementTests{"vitest", 2, 1, 0}) {
		t.Fatal("wrong tests or stale coverage after retry")
	}
}

func TestReleasedCLI(t *testing.T) {
	for _, example := range []struct{ asset, mode string }{
		{"example-plan.json", "legacy-unbound"},
		{"example-harness-plan.json", "candidate-bound"},
	} {
		t.Run(example.mode, func(t *testing.T) {
			cfg := disposable(t)
			cfg.Runtime, cfg.Python = os.Getenv("PYRAMID_TEST_RUNTIME"), os.Getenv("PYRAMID_TEST_PYTHON")
			if !canonical(cfg.Runtime) || !filepath.IsAbs(cfg.Python) {
				t.Fatal("provide a trusted PYRAMID_TEST_RUNTIME and PYRAMID_TEST_PYTHON")
			}
			asset := func(name string) string { return filepath.Join(cfg.Runtime, "assets", name) }
			fixtureCLI(t, cfg, "create", "--mode", "greenfield", "--actor", "planner", "--plan", asset(example.asset))
			log := &trace{cfg: cfg, t: t}
			r := log.reader()
			active := log.poll(r, 4)
			completePublication(t, active)
			if active.Progress == nil || active.Progress.Primary == 0 || active.Progress.Executable == 0 || active.Progress.Implemented != 0 || active.Progress.WithCriteria > active.Progress.Executable || active.Revision.Commit == "" || active.Revision.BranchKey == "" {
				t.Fatal("incomplete delivery evidence")
			}
			// The atomic reply has no list of holds. Never call that an empty one.
			if (active.Current.Holds == nil) != r.snapshot || len(active.Current.Holds) != 0 || active.Current.Outcome == "" || active.Lifecycle != "active" || active.VerificationMode != example.mode || active.Context.GraphVersion != 1 ||
				!slices.Equal(active.Current.Ready, []string{"RESEARCH-101"}) || !slices.Equal(active.Current.Serial, active.Current.Ready) ||
				active.Atomic != r.snapshot || (active.Coverage == nil) == r.snapshot || active.Coverage != nil && active.Coverage.Required != "unspecified" ||
				len(active.Observations) != 1 || active.Observations[0].Type != "pyramid.plan.created" {
				t.Fatal("active projection differs from example")
			}
			var nativeStatus struct {
				Context                         nativeContext
				Ready, Working, Paused, Blocked []string
				Gates                           []Gate
			}
			must(t, json.Unmarshal(fixtureCLI(t, cfg, "inspect", "--status", "--full"), &nativeStatus))
			if active.Context != nativeStatus.Context.value() || !slices.Equal(active.Current.Ready, nativeStatus.Ready) ||
				!slices.Equal(active.Current.Blocked, nativeStatus.Blocked) || !slices.Equal(active.RecordedGates, nativeStatus.Gates) {
				t.Fatal("native status mismatch")
			}
			if example.mode != "legacy-unbound" {
				fixtureCLI(t, cfg, "take", "--actor", "fixture", "--node", "RESEARCH-101")
				fixtureCLI(t, cfg, "update", "--actor", "fixture", "--node", "RESEARCH-101", "--status", "blocked", "--reason", "synthetic")
				blocked := log.poll(r, 5)
				completePublication(t, blocked)
				if !slices.Equal(blocked.Current.Holds, []string{"RESEARCH-101"}) || !slices.Contains(blocked.Current.Blocked, "RESEARCH-101") || len(blocked.Continuations) != 1 || blocked.Continuations[0].Execution != "working" {
					t.Fatal("blocked execution lost its continuation")
				}
				t.Logf("%s active/blocked: %d CLI queries, %d Git reads including bind, unchanged inventories", r.bound.release, len(log.calls), log.git)
				return
			}
			fixtureCLI(t, cfg, "archive", "--actor", "planner", "--reason", "synthetic")
			if got := log.poll(r, 2); got.Lifecycle != "archived" || len(got.Current.Ready) != 0 {
				t.Fatal("archive still actionable")
			}
			fixtureCLI(t, cfg, "restore", "--actor", "planner", "--reason", "synthetic", "--archive", "PLAN-001")
			restored := log.poll(r, 4)
			completePublication(t, restored)
			if restored.Context.GraphVersion != 3 || restored.Lifecycle != "active" || !slices.Equal(restored.Current.Ready, active.Current.Ready) ||
				len(restored.Observations) != 3 || restored.Observations[2].Type != "pyramid.plan.restored" {
				t.Fatal("restore mismatch")
			}

			fixtureCLI(t, cfg, "take", "--actor", "fixture", "--node", "RESEARCH-101")
			working := log.poll(r, 5)
			if len(working.Continuations) != 1 || working.Continuations[0].SavedCheckpoint {
				t.Fatal("unexpected working checkpoint")
			}
			var detail struct{ Nodes []struct{ Guard string } }
			must(t, json.Unmarshal(fixtureCLI(t, cfg, "inspect", "--continuation", "RESEARCH-101"), &detail))
			delta := filepath.Join(filepath.Dir(cfg.Root), "delta.json")
			write(t, delta, `{"summary":"PRIVATE","recommended_first_action":"PRIVATE"}`)
			fixtureCLI(t, cfg, "checkpoint", "--actor", "fixture", "--node", "RESEARCH-101", "--expected-guard", detail.Nodes[0].Guard, "--delta", delta)
			saved := log.poll(r, 5)
			if saved.Context != working.Context || !saved.Continuations[0].SavedCheckpoint {
				t.Fatal("missed independent checkpoint")
			}
			fixtureCLI(t, cfg, "pause", "--actor", "fixture", "--node", "RESEARCH-101", "--reason", "hold", "--handoff", asset("example-handoff-draft.json"))
			paused := log.poll(r, 5)
			completePublication(t, paused)
			if paused.Context.GraphVersion != 5 || !slices.Equal(paused.Current.Paused, []string{"RESEARCH-101"}) ||
				!slices.Equal(paused.Continuations, []Continuation{{"RESEARCH-101", "paused", true, true, "unknown"}}) {
				t.Fatal("pause mismatch")
			}
			write(t, filepath.Join(cfg.Root, "tracked"), "edited without publishing a graph or checkpoint\n")
			changed := log.poll(r, 5)
			if paused.Context != changed.Context || !slices.Equal(paused.Continuations, changed.Continuations) {
				t.Fatal("source comparison incorrectly confirmed")
			}
			t.Logf("%s active/archive/restore/working/checkpoint/pause/edit: %d CLI queries, %d Git reads including bind, unchanged inventories", r.bound.release, len(log.calls), log.git)
		})
	}
}
