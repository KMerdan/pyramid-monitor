//go:build integration

package pyramid

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Core itself decides which files a read needs. Deny one of each kind that a
// real project holds. The list in this package must be neither shorter than
// that, or a denied project looks damaged, nor longer, or a file that nobody
// opens could hide a project.
func TestDeniedFilesOfCore(t *testing.T) {
	for _, mode := range []string{"greenfield", "brownfield"} {
		t.Run(mode, func(t *testing.T) {
			cfg := disposable(t)
			cfg.Runtime, cfg.Python = os.Getenv("PYRAMID_TEST_RUNTIME"), os.Getenv("PYRAMID_TEST_PYTHON")
			if !canonical(cfg.Runtime) || !filepath.IsAbs(cfg.Python) {
				t.Fatal("provide a trusted PYRAMID_TEST_RUNTIME and PYRAMID_TEST_PYTHON")
			}
			asset := func(name string) string { return filepath.Join(cfg.Runtime, "assets", name) }
			create := []string{"--mode", mode, "--actor", "planner", "--plan", asset("example-plan.json")}
			if mode == "brownfield" {
				create = append(create, "--baseline", asset("example-baseline.json"), "--assurance", asset("example-assurance.json"))
			}
			fixtureCLI(t, cfg, "create", create...)
			if mode == "greenfield" {
				fixtureCLI(t, cfg, "archive", "--actor", "planner", "--reason", "synthetic")
				fixtureCLI(t, cfg, "restore", "--actor", "planner", "--reason", "synthetic", "--archive", "PLAN-001")
				fixtureCLI(t, cfg, "take", "--actor", "fixture", "--node", "RESEARCH-101")
				var detail struct{ Nodes []struct{ Guard string } }
				must(t, json.Unmarshal(fixtureCLI(t, cfg, "inspect", "--continuation", "RESEARCH-101"), &detail))
				delta := filepath.Join(filepath.Dir(cfg.Root), "delta.json")
				write(t, delta, `{"summary":"PRIVATE","recommended_first_action":"PRIVATE"}`)
				fixtureCLI(t, cfg, "checkpoint", "--actor", "fixture", "--node", "RESEARCH-101", "--expected-guard", detail.Nodes[0].Guard, "--delta", delta)
				fixtureCLI(t, cfg, "pause", "--actor", "fixture", "--node", "RESEARCH-101", "--reason", "hold", "--handoff", asset("example-handoff-draft.json"))
			}
			log := &trace{cfg: cfg, t: t}
			var within, query string // out of reach only while this query runs
			r, err := bind(t.Context(), cfg, func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
				if path := within; path != "" && slices.Contains(cmd.Args, query) {
					restore := deny(t, path)
					defer func() {
						restore()
						if info, err := os.Stat(path); err == nil && info.IsDir() {
							entry(t, path)
						} else {
							replaced(t, path)
						}
					}()
				}
				return log.run(ctx, cmd)
			})
			must(t, err)
			good, err := r.Read(t.Context(), fixedClock)
			must(t, err)

			meta := filepath.Join(cfg.Root, ".pyramid")
			kinds, seen := map[string]bool{}, map[bool][]string{}
			visit := func(path string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				name, err := filepath.Rel(meta, path)
				must(t, err)
				kind := name
				switch dir := filepath.Dir(name); {
				case strings.HasPrefix(name, "archives/"):
					kind = "archives"
				case strings.HasPrefix(name, "../"):
					kind = "checkpoint" + filepath.Ext(name)
				case dir == "events" || dir == "history/records" || dir == "handoffs":
					kind = dir + filepath.Ext(name)
				}
				if kinds[kind] {
					return nil
				}
				kinds[kind] = true
				need := name == "lock" && (r.snapshot || r.repairs) || kind == "checkpoint.head" || slices.ContainsFunc(needed, func(n string) bool { return name == n || strings.HasPrefix(name, n+"/") })
				seen[need] = append(seen[need], kind)
				restore := deny(t, path)
				defer restore()
				switch view, err := r.Read(t.Context(), fixedClock); {
				case r.snapshot && (kind == "checkpoint.head" || kind == "checkpoint"):
					// Newer Core can keep a public handoff when a private head
					// or its payload is unreadable. Check the native reply.
					must(t, err)
					var native observation
					must(t, json.Unmarshal(fixtureCLI(t, cfg, "inspect", "--snapshot", "--max-agents", "3"), &native))
					_, unknown := native.Omitted["continuation"]
					_, omitted := view.Omitted["continuation"]
					if !unknown {
						if kind == "checkpoint.head" || !reflect.DeepEqual(view, good) {
							t.Error("denied checkpoint still advertised")
						}
					} else if !omitted || native.Continuation == nil || len(view.Continuations) != len(native.Continuation.Nodes) ||
						len(view.Continuations) > 1 || len(view.Continuations) == 1 && view.Continuations[0] != (Continuation{"RESEARCH-101", "paused", false, true, "unknown"}) {
						t.Error("a partial checkpoint lost the public handoff or asserted private evidence")
					}
				case need:
					if err != ErrAccess || !reflect.DeepEqual(view, Snapshot{}) {
						t.Errorf("%s is needed but gave %v", name, err)
					}
				case err != nil || !reflect.DeepEqual(view, good):
					t.Errorf("%s is not needed but gave %v", name, err)
				}
				restore()
				if !need || kind == "checkpoint.head" && r.snapshot || name == "lock" && !r.snapshot {
					return nil
				}
				// The file is open again and another one before the reader looks.
				// Only Core has seen the denial. It says so, but a snapshot just
				// says that something was unavailable. The lock is needed by the
				// reader alone, before each query, and by a snapshot.
				want := ErrAccess
				if within, query = path, "validate"; r.snapshot {
					query, want = "--snapshot", ErrUnsure
				} else if kind == "checkpoint.head" {
					query = "--continuation"
				}
				view, err := r.Read(t.Context(), fixedClock)
				within = ""
				if err != want || !reflect.DeepEqual(view, Snapshot{}) {
					t.Errorf("%s was out of reach for a moment but gave %v", name, err)
				}
				return nil
			}
			// Newer runtimes bind a checkpoint to the lock's identity and
			// change time. Even a restored chmod selects another workspace.
			// Test the lock last, while the rest still use the saved draft.
			lock := filepath.Join(meta, "lock")
			must(t, filepath.WalkDir(meta, func(path string, entry fs.DirEntry, err error) error {
				if path == lock {
					return err
				}
				return visit(path, entry, err)
			}))
			if mode == "greenfield" {
				must(t, filepath.WalkDir(cfg.CheckpointDir, visit))
			}
			want := []string{"plan.json", "state.json", "project.json", "head.json", "history/head.json", "history/records.json", "events.json"}
			if mode == "brownfield" {
				want = append(want, "baseline.json", "assurance.json")
			} else {
				want = append(want, "handoffs.json", "handoffs.md", "checkpoint.head")
			}
			for _, kind := range want {
				if !slices.Contains(seen[true], kind) {
					t.Errorf("no %s in %v", kind, seen[true])
				}
			}
			if !slices.Contains(seen[false], "graph.json") || !slices.Contains(seen[false], "ready.json") {
				t.Errorf("tried only %v without effect", seen[false])
			}
			// The same with a directory. Core names some of them and calls what
			// is in the others missing. Which ones depends on its Python.
			queries, unnamed := []string{"validate", "--status", "--continuation", "--parallel-ready"}, []string{}
			if r.snapshot {
				queries = []string{"--snapshot"}
			}
			for _, name := range []string{"events", "handoffs", "history", "history/records"} {
				if _, err := os.Stat(filepath.Join(meta, name)); err != nil {
					continue
				}
				for _, query = range queries {
					within = filepath.Join(meta, name)
					view, err := r.Read(t.Context(), fixedClock)
					within = ""
					// The reader itself looks into history for an unfinished
					// change while a query runs, so it can meet that denial.
					if err != ErrUnsure && (err != ErrAccess || r.snapshot && name != "history") || !reflect.DeepEqual(view, Snapshot{}) {
						t.Errorf("%s was out of reach for a moment during %s but gave %v", name, query, err)
					}
					if err == ErrUnsure {
						unnamed = append(unnamed, name+" "+query)
					}
				}
			}
			if mode == "greenfield" {
				if !slices.Contains(unnamed, "handoffs "+queries[0]) {
					t.Errorf("Core named a denied directory of handoffs, only %v were unnamed", unnamed)
				}
				// One that is really gone is missing, and that is all.
				files, err := filepath.Glob(filepath.Join(meta, "handoffs/*.json"))
				must(t, err)
				must(t, os.Rename(files[0], files[0]+".aside"))
				if _, err := r.Read(t.Context(), fixedClock); !errors.Is(err, ErrInvalid) {
					t.Errorf("a missing handoff gave %v", err)
				}
				must(t, os.Rename(files[0]+".aside", files[0]))
			}
			again, err := r.Read(t.Context(), fixedClock)
			if err != nil || !reflect.DeepEqual(again, good) {
				t.Fatalf("no reading after access came back: %v", err)
			}
			if _, err := os.Lstat(lock); !os.IsNotExist(err) {
				must(t, filepath.WalkDir(lock, visit))
				restored, err := r.Read(t.Context(), fixedClock)
				must(t, err)
				if mode == "greenfield" {
					var current struct{ Nodes []activeRow }
					must(t, json.Unmarshal(fixtureCLI(t, cfg, "inspect", "--continuation"), &current))
					if len(current.Nodes) != 1 || len(good.Continuations) != 1 {
						t.Fatal("missing paused task after lock replacement")
					}
					good.Continuations[0].SavedCheckpoint = current.Nodes[0].Checkpoint != ""
				}
				if !reflect.DeepEqual(restored, good) {
					t.Fatal("unrelated data changed after restoring lock access")
				}
			}
			t.Logf("needed %v, not needed %v, without a word about access %v", seen[true], seen[false], unnamed)
		})
	}
}

// The same for the repository, in both layouts and with both kinds of plans.
// What no reading of this release needs must not be able to take one away. Only
// a plan that measures changed lines needs single objects, and none here does.
func TestDeniedGitOfCore(t *testing.T) {
	for _, plan := range []string{"example-plan.json", "example-harness-plan.json"} {
		for _, layout := range []string{"regular", "linked"} {
			t.Run(plan+" "+layout, func(t *testing.T) {
				t.Parallel()
				cfg := disposable(t)
				cfg.Runtime, cfg.Python = os.Getenv("PYRAMID_TEST_RUNTIME"), os.Getenv("PYRAMID_TEST_PYTHON")
				if !canonical(cfg.Runtime) || !filepath.IsAbs(cfg.Python) {
					t.Fatal("provide a trusted PYRAMID_TEST_RUNTIME and PYRAMID_TEST_PYTHON")
				}
				repository := filepath.Join(cfg.Root, ".git")
				if layout == "linked" {
					cfg = linked(t, cfg)
				}
				fixtureCLI(t, cfg, "create", "--mode", "greenfield", "--actor", "planner", "--plan", filepath.Join(cfg.Runtime, "assets", plan))
				fixtureCLI(t, cfg, "take", "--actor", "fixture", "--node", "RESEARCH-101")
				r := (&trace{cfg: cfg, t: t}).reader()
				good, err := r.Read(t.Context(), fixedClock)
				must(t, err)
				at, err := Probe(t.Context(), cfg)
				must(t, err)
				depends := at.Depends(cfg.Root)

				kinds, seen := map[string]bool{}, map[bool][]string{}
				try := func(path, name string) {
					parts := strings.Split(name, "/")
					if parts[0] == "objects" && len(parts) > 1 && len(parts[1]) == 2 {
						name = "objects/xx" + strings.Repeat("/one", len(parts)-2)
					}
					if kinds[name] {
						return
					}
					kinds[name] = true
					restore := deny(t, path)
					view, err := r.Read(t.Context(), fixedClock)
					restore()
					used := err != nil || !reflect.DeepEqual(view, good)
					if err != nil && err != ErrAccess {
						t.Errorf("%s gave %v", name, err)
					}
					if listed := slices.Contains(depends, path) && !strings.HasPrefix(name, "objects/"); listed != used {
						t.Errorf("%s: used %v, listed %v", name, used, listed)
					}
					seen[used] = append(seen[used], name)
				}
				must(t, filepath.WalkDir(repository, func(path string, _ fs.DirEntry, err error) error {
					if err == nil {
						name, _ := filepath.Rel(repository, path)
						try(path, name)
					}
					return err
				}))
				want := []string{".", "HEAD", "config", "objects", "refs", "refs/heads", "refs/heads/main"}
				if layout == "linked" {
					try(filepath.Join(cfg.Root, ".git"), "link")
					try(filepath.Dir(repository), "checkout")
					want = []string{".", "link", "checkout", "worktrees", "worktrees/linked", "worktrees/linked/HEAD", "worktrees/linked/gitdir", "worktrees/linked/commondir", "config", "objects", "refs", "refs/heads", "refs/heads/linked"}
				}
				for _, name := range want {
					if !slices.Contains(seen[true], name) {
						t.Errorf("no %s in %v", name, seen[true])
					}
				}
				for _, name := range []string{"index", "logs", "objects/xx", "objects/xx/one"} {
					if !slices.Contains(seen[false], name) {
						t.Errorf("no %s in %v", name, seen[false])
					}
				}
				if again, err := r.Read(t.Context(), fixedClock); err != nil || !reflect.DeepEqual(again, good) {
					t.Fatalf("no reading after access came back: %v", err)
				}
				t.Logf("used %v, not used %v", seen[true], seen[false])
			})
		}
	}
}
