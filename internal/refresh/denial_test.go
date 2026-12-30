package refresh

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// watched is a Pyramid project in a Git checkout with everything that a read
// can need. Its installation is there but never runs.
type watched struct {
	t                                *testing.T
	reg                              *store.Registration
	in                               Inputs
	root, meta, parent, own          string // own holds this plan's checkpoints
	marker, record, shared, ref, obj string
	edits                            int
}

func watch54(t *testing.T, linked bool) *watched {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	db, base := fixture(t)
	w := &watched{t: t, parent: filepath.Join(base, "parent")}
	w.root = filepath.Join(w.parent, "project")
	main := w.root
	if linked {
		main = filepath.Join(base, "main")
	}
	put(t, filepath.Join(main, "src/deeper/one"), "one")
	git(t, main, "init", "-q", "--template=", "--initial-branch=main")
	git(t, main, "add", "src")
	git(t, main, "commit", "-qm", "initial")
	w.shared, w.ref = filepath.Join(main, ".git"), "refs/heads/main"
	w.marker, w.record = w.shared, w.shared
	if linked {
		must(t, os.Mkdir(w.parent, 0700))
		git(t, main, "worktree", "add", "-qb", "side", w.root)
		w.marker, w.record, w.ref = filepath.Join(w.root, ".git"), filepath.Join(w.shared, "worktrees/project"), "refs/heads/side"
	}
	objects, err := filepath.Glob(filepath.Join(w.shared, "objects/??/*"))
	must(t, err)
	w.obj = objects[0]

	w.meta = filepath.Join(w.root, ".pyramid")
	put(t, filepath.Join(w.meta, "project.json"), `{"schema":"pyramid-project-v1","format_version":3,"plan_id":"PLAN-001","created_at":"2026-12-20T00:00:00Z"}`)
	for _, name := range []string{"plan.json", "graph.json", "lock", "events/one.json", "history/records/one.json", "archives/old/plan.json"} {
		put(t, filepath.Join(w.meta, name), "{}")
	}
	w.in = Inputs{CheckpointDir: filepath.Join(base, "private/checkpoints"), Runtime: filepath.Join(base, "runtime"), Python: "/usr/bin/true", ActivityDir: filepath.Join(base, "usage")}
	put(t, filepath.Join(w.in.Runtime, ".codex-plugin/plugin.json"), `{"name":"pyramid-task","version":"5.4.0"}`)
	put(t, filepath.Join(w.in.Runtime, "scripts/pyramid.py"), "")
	put(t, filepath.Join(w.in.ActivityDir, "usage.sqlite3"), "")
	at, err := pyramid.Probe(t.Context(), pyramid.Config{Root: w.root, CheckpointDir: w.in.CheckpointDir})
	must(t, err)
	w.own = at.Workspace
	for _, name := range []string{strings.Repeat("a", 64), strings.Repeat("a", 64) + ".head", "../" + strings.Repeat("b", 64) + "/one"} {
		put(t, filepath.Join(w.own, name), "{}")
	}
	w.reg, err = db.Register(t.Context(), store.Project{Root: w.root, Metadata: ".pyramid"})
	must(t, err)
	return w
}

// edit makes a read necessary.
func (w *watched) edit() {
	w.edits++
	put(w.t, filepath.Join(w.root, "src/deeper/one"), fmt.Sprint(w.edits))
}

// These run inside a read, where a test must not end.
func (w *watched) blink(path string) {
	info, err := os.Lstat(path)
	if err == nil {
		err = errors.Join(os.Chmod(path, 0), os.Chmod(path, info.Mode()))
	}
	if err != nil {
		w.t.Error(err)
	}
}

func (w *watched) deny(path string) (restore func()) {
	info, err := os.Lstat(path)
	if err == nil {
		err = os.Chmod(path, 0)
	}
	if err != nil {
		w.t.Error(err)
		return func() {}
	}
	return func() { must(w.t, os.Chmod(path, info.Mode())) }
}

func (w *watched) write(path, text string) {
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		w.t.Error(err)
	}
}

func (w *watched) git(args ...string) {
	cmd := exec.Command("/usr/bin/git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	cmd.Dir, cmd.Env = w.root, []string{"PATH=/usr/bin:/bin", "HOME=" + w.parent, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	if out, err := cmd.CombinedOutput(); err != nil {
		w.t.Errorf("fixture Git: %v %s", err, out)
	}
}

// Core and Git run on their own. A permission that is gone just while they do
// can turn into a failure without a reason or into an answer that lacks
// something. Neither that answer nor the reading of before may show then. A
// change of content and a file that nobody opens are no denial.
func TestDenialWithinARead(t *testing.T) {
	for _, linked := range []bool{false, true} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("linked %v fails %v", linked, fails), func(t *testing.T) {
				t.Parallel()
				w := watch54(t, linked)
				s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
				var during func()
				var h *Binding[int]
				reads, kept := 0, false
				h, err := s.Add(w.reg, w.in, func(ctx context.Context, _ Changes, prev *int) (int, error) {
					reads++
					if act := during; act != nil {
						during = nil
						act()
						if fails {
							return 0, pyramid.ErrInvalid
						}
						return -reads, nil
					}
					kept = prev != nil
					if reads > 1 {
						if snap, err := h.Snapshot(ctx); kept != (err == nil) || !kept && !errors.Is(err, ErrUnavailable) {
							t.Errorf("reading %d while the next read runs, %v", snap.Value, err)
						}
					}
					return reads, nil
				})
				must(t, err)
				read := func(act func()) (before, after Snapshot[int], count int) {
					t.Helper()
					before, count = get(t, h), reads
					during, kept = act, false
					w.edit()
					h.Hint()
					settled(t, s, 0)
					return before, get(t, h), reads - count
				}

				in := func(dir string, names ...string) (all []string) {
					for _, name := range names {
						all = append(all, filepath.Join(dir, name))
					}
					return all
				}
				paths := slices.Concat([]string{w.parent, w.root, w.own, w.marker, w.record, w.shared, w.obj, filepath.Dir(w.obj)},
					in(w.meta, "", "plan.json", "project.json", "lock", "events", "events/one.json", "history/records", "history/records/one.json", "archives", "archives/old"),
					in(w.root, "src", "src/deeper"), in(w.own, strings.Repeat("a", 64)+".head", ".."), in(w.record, "HEAD"),
					in(w.shared, "config", "objects", "objects/pack", "refs", "refs/heads", w.ref))
				if linked {
					paths = append(paths, in(w.record, "commondir", "gitdir", "..")...)
					paths = append(paths, filepath.Dir(w.shared)) // the other checkout
				}
				for _, path := range paths {
					before, after, count := read(func() { w.blink(path) })
					told := false
					select {
					case <-before.Changed:
						told = true
					default:
					}
					if after.Value != reads || after.Stale || after.Cursor == before.Cursor || count != 2 || kept || !told {
						t.Errorf("%s: reading %d, stale %v, after %d reads", strings.TrimPrefix(path, filepath.Dir(w.parent)), after.Value, after.Stale, count)
					}
				}

				quiet := map[string]func(){
					"a source file":       func() { w.blink(filepath.Join(w.root, "src/deeper/one")) },
					"a generated file":    func() { w.blink(filepath.Join(w.meta, "graph.json")) },
					"an archived file":    func() { w.blink(filepath.Join(w.meta, "archives/old/plan.json")) },
					"an older checkpoint": func() { w.blink(filepath.Join(w.own, strings.Repeat("a", 64))) },
					"another plan":        func() { w.blink(filepath.Join(w.own, "../"+strings.Repeat("b", 64))) },
					"the index":           func() { w.blink(filepath.Join(w.record, "index")) },
					"the branch log":      func() { w.blink(filepath.Join(w.shared, "logs")) },
					"the activity":        func() { w.blink(w.in.ActivityDir) },
					"a new plan":          func() { w.write(filepath.Join(w.meta, "plan.json"), fmt.Sprint(reads)) },
					"an event":            func() { w.write(filepath.Join(w.meta, "events", fmt.Sprint(reads)), "") },
					"a checkpoint":        func() { w.write(filepath.Join(w.own, strings.Repeat("a", 64)+".head"), fmt.Sprint(reads)) },
					"a commit":            func() { w.git("commit", "-q", "--allow-empty", "-m", "next") },
					"another branch":      func() { w.git("checkout", "-qb", fmt.Sprint("topic-", reads)) },
					"a setting":           func() { w.git("config", "monitor.test", fmt.Sprint(reads)) },
					"a packed repository": func() { w.git("gc", "-q") },
					"a file with its old age": func() {
						w.write(filepath.Join(w.meta, "graph.json"), "[]")
						os.Chtimes(filepath.Join(w.meta, "graph.json"), time.Unix(1, 0), time.Unix(1, 0))
					},
				}
				if linked {
					quiet["the HEAD of the other checkout"] = func() { w.blink(filepath.Join(w.shared, "HEAD")) }
				}
				for name, act := range quiet {
					before, after, count := read(act)
					switch {
					case fails:
						if !after.Stale || after.Value != before.Value || after.CheckedAt != before.CheckedAt || count != 1 {
							t.Errorf("%s: a failed read gave reading %d, stale %v, after %d reads", name, after.Value, after.Stale, count)
						}
					case count == 1 && after.Value == -reads && !after.Stale: // took no notice
					case count != 2 || after.Value != reads || after.Stale || !kept:
						t.Errorf("%s: reading %d, stale %v, after %d reads, kept the one of before: %v", name, after.Value, after.Stale, count, kept)
					}
				}
			})
		}
	}
}

// The read that follows a denial can meet the next one. Neither its answer nor
// the reading from before the first one may show, however often that happens.
func TestDeniedAgainWhileReadingAgain(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked %v", linked), func(t *testing.T) {
			t.Parallel()
			w := watch54(t, linked)
			s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
			var during []func() // one for each read
			var h *Binding[int]
			reads := 0
			h, err := s.Add(w.reg, w.in, func(ctx context.Context, _ Changes, prev *int) (int, error) {
				reads++
				if len(during) == 0 {
					if denied(filepath.Join(w.meta, "plan.json")) {
						return 0, pyramid.ErrAccess // as the reader does
					}
					return reads, nil
				}
				act := during[0]
				during = during[1:]
				if reads > 1 {
					if snap, err := h.Snapshot(ctx); (prev == nil) != errors.Is(err, ErrUnavailable) {
						t.Errorf("reading %d while read %d runs, %v", snap.Value, reads, err)
					}
				}
				act()
				return -reads, nil
			})
			must(t, err)
			for _, path := range []string{w.parent, w.root, w.marker, filepath.Join(w.record, "HEAD"), filepath.Join(w.shared, "config"), filepath.Join(w.shared, w.ref), w.obj, filepath.Join(w.meta, "plan.json"), w.own} {
				name := strings.TrimPrefix(path, filepath.Dir(w.parent))
				blink := func() { w.blink(path) }

				// Three in a row, each over before anybody looks.
				first := get(t, h)
				count := reads
				during = []func(){blink, blink, blink}
				w.edit()
				h.Hint()
				settled(t, s, 0)
				next := get(t, h)
				if reads-count != 4 || next.Value != reads || next.Stale || next.Cursor == first.Cursor {
					t.Errorf("%s: %d reads gave reading %d, stale %v", name, reads-count, next.Value, next.Stale)
				}

				// The second one lasts for a while. There is no attempt until
				// the next pass, and nothing to show before that has succeeded.
				restore := func() {}
				during = []func(){blink, func() { restore = w.deny(path) }}
				w.edit()
				h.Hint()
				settled(t, s, 0)
				if snap, err := h.Snapshot(t.Context()); path != w.obj && (err == nil || errors.Is(err, store.ErrScope)) {
					t.Errorf("%s: reading %d, stale %v, while it is denied", name, snap.Value, snap.Stale)
				}
				restore()
				if snap, err := h.Snapshot(t.Context()); path != w.obj && !errors.Is(err, ErrUnavailable) {
					t.Errorf("%s: reading %d, stale %v, %v, before another read", name, snap.Value, snap.Stale, err)
				}
				h.Hint()
				settled(t, s, 0)
				if last := get(t, h); last.Value != reads || last.Stale || last.Value <= next.Value {
					t.Errorf("%s: reading %d, stale %v, after all", name, last.Value, last.Stale)
				}
			}
		})
	}
}

// Something else can go wrong in the same moment, for example a change that is
// cut short. That stops the second look, but must not hide the denial.
func TestDenialBesideAnotherFailure(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked %v", linked), func(t *testing.T) {
			t.Parallel()
			w := watch54(t, linked)
			marker := filepath.Join(w.meta, "model-runs/reselection.pending.json")
			must(t, os.Mkdir(filepath.Dir(marker), 0700))
			s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
			var during func()
			reads := 0
			h, err := s.Add(w.reg, w.in, func(context.Context, Changes, *int) (int, error) {
				reads++
				if act := during; act != nil {
					during = nil
					act()
					w.write(marker, "{}")
				}
				return reads, nil
			})
			must(t, err)
			poll := func() (Snapshot[int], error) {
				h.Hint()
				settled(t, s, 0)
				return h.Snapshot(t.Context())
			}
			for _, path := range []string{"", w.parent, w.marker, filepath.Join(w.record, "HEAD"), w.obj, w.own, w.meta, filepath.Join(w.meta, "plan.json"), filepath.Join(w.root, "src/deeper")} {
				before := get(t, h)
				during = func() {
					if path != "" {
						w.blink(path)
					}
				}
				w.edit()
				snap, err := poll()
				if path == "" && (err != nil || !snap.Stale || !snap.Recovery || snap.Value != before.Value) {
					t.Errorf("an interruption alone gave %+v, %v", snap, err)
				}
				if path != "" && !errors.Is(err, ErrUnavailable) {
					t.Errorf("%s: got reading %d of before, stale %v, %v", strings.TrimPrefix(path, filepath.Dir(w.parent)), snap.Value, snap.Stale, err)
				}
				must(t, os.Remove(marker))
				if snap, err = poll(); err != nil || snap.Stale || snap.Value != reads || snap.Value == before.Value {
					t.Fatalf("%s: no new reading, %+v, %v", path, snap, err)
				}
			}
		})
	}
}

// A denial that the read itself met counts from then on. Another look takes
// longer than sending the earlier reading once more.
func TestDenialCountsBeforeAnotherLook(t *testing.T) {
	w := watch54(t, false)
	var failed bool
	var known uint64
	var counted []bool
	w.in.ProbeHistory = func(context.Context) (none [32]byte, err error) {
		if failed {
			counted = append(counted, w.reg.Denials() > known)
		}
		return none, nil
	}
	s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
	h, err := s.Add(w.reg, w.in, func(_ context.Context, _ Changes, prev *int) (int, error) {
		if failed = prev != nil; failed {
			known = w.reg.Denials()
			return 0, pyramid.ErrAccess
		}
		return 1, nil
	})
	must(t, err)
	get(t, h)
	w.edit()
	h.Hint()
	settled(t, s, 0)
	if !slices.Equal(counted, []bool{true}) {
		t.Fatalf("the second look found the denial counted: %v", counted)
	}
}

// An answer can lack an object that nobody could open at the time, and still
// be right. Another one is due as soon as the object is back, although nothing
// else has changed.
func TestObjectsComeBack(t *testing.T) {
	w := watch54(t, false)
	s := pool[Changes](t, Config{Interval: time.Hour, PollOnly: true})
	reads := 0
	h, err := s.Add(w.reg, w.in, func(_ context.Context, c Changes, prev *Changes) (Changes, error) { reads++; return c, nil })
	must(t, err)
	get(t, h)
	poll := func(what string, want int) Snapshot[Changes] {
		t.Helper()
		before := reads
		h.Hint()
		settled(t, s, 0)
		snap := get(t, h)
		if reads-before != want || snap.Stale || want > 0 && !snap.Value.Pyramid() {
			t.Fatalf("%s: %d reads, %+v", what, reads-before, snap)
		}
		return snap
	}
	poll("idle", 0)
	pack := filepath.Join(w.shared, "objects/pack")
	put(t, filepath.Join(pack, "pack-1.pack"), "") // a directory of its own until then
	poll("another pack", 0)
	for _, path := range []string{filepath.Dir(w.obj), pack, filepath.Join(pack, "pack-1.pack")} {
		restore := deny(t, path)
		if snap := poll(path+" denied", 1); snap.Value != (Changes{Git: true}) {
			t.Errorf("%s: read because of %+v", path, snap.Value)
		}
		poll(path+" still denied", 0)
		restore()
		poll(path+" back", 1)
		poll(path+" and idle", 0)
	}
	// There can be thousands of objects. One that is lost between two reads
	// shows with the next, and its return is noticed at once.
	restore := deny(t, w.obj)
	w.edit()
	poll("an object denied", 1)
	poll("an object still denied", 0)
	restore()
	if snap := poll("an object back", 1); snap.Value != (Changes{Git: true}) {
		t.Errorf("read because of %+v", snap.Value)
	}
	poll("idle again", 0)
}

// A repository that Git does not accept is no denial and no replacement. There
// is nothing to show until it is repaired, and then the same grant goes on.
func TestDamagedRepositoryShowsNothing(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked %v", linked), func(t *testing.T) {
			t.Parallel()
			w := watch54(t, linked)
			s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
			reads := 0
			h, err := s.Add(w.reg, w.in, func(_ context.Context, _ Changes, prev *int) (int, error) {
				reads++
				if prev != nil {
					t.Error("built on a reading that should be gone")
				}
				return reads, nil
			})
			must(t, err)
			for _, file := range []string{filepath.Join(w.record, "HEAD"), filepath.Join(w.shared, "config"), filepath.Join(w.shared, w.ref)} {
				first := get(t, h)
				before, err := os.ReadFile(file)
				must(t, err)
				for _, damage := range []func(){
					func() { must(t, os.WriteFile(file, []byte("[damaged\n"), 0600)) },
					func() { must(t, os.WriteFile(file, nil, 0600)) },
				} {
					if damage(); strings.HasSuffix(file, "config") {
						must(t, os.WriteFile(file, []byte("[damaged\n"), 0600)) // an empty one is fine
					}
					h.Hint()
					settled(t, s, 0)
					if snap, err := h.Snapshot(t.Context()); err == nil || errors.Is(err, store.ErrScope) || !snap.CheckedAt.IsZero() {
						t.Fatalf("%s: got %+v, %v", file, snap, err)
					}
				}
				must(t, os.WriteFile(file, before, 0600))
				h.Hint()
				settled(t, s, 0)
				if next := get(t, h); next.Value != first.Value+1 || next.Stale || !next.CheckedAt.After(first.CheckedAt) {
					t.Fatalf("%s: no new reading %+v", file, next)
				}
			}
		})
	}
}

// Only a lost permission may leave the trace that one leaves. A false alarm
// costs a reading that was right.
func TestOrdinaryWorkIsNoDenial(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked %v", linked), func(t *testing.T) {
			t.Parallel()
			w := watch54(t, linked)
			look := func() notes {
				at, err := pyramid.Probe(t.Context(), pyramid.Config{Root: w.root, CheckpointDir: w.in.CheckpointDir, Runtime: w.in.Runtime, Python: w.in.Python})
				must(t, err)
				n := notes{}
				n.way(w.root)
				n.look(at.Depends(w.root)...)
				n.look(at.Objects()...)
				return n
			}
			other := filepath.Join(filepath.Dir(w.parent), "other")
			branch := filepath.Base(w.ref)
			for _, line := range []string{
				"add src", "commit -qm edited", "commit -q --amend -m again", "tag one", "branch next", "checkout -q next", "commit -q --allow-empty -m next", "checkout -q " + branch,
				"merge -q --no-ff -m merged next", "reset -q --hard HEAD~1", "cherry-pick --allow-empty next", "branch -m next later", "checkout -q --detach", "checkout -q " + branch,
				"clone -q --bare . " + other, "remote add origin " + other, "fetch -q origin", "branch -q --set-upstream-to origin/" + branch, "push -q origin later",
				"worktree add -q --detach " + other + "-tree", "worktree move " + other + "-tree " + other + "-moved", "worktree remove " + other + "-moved", "worktree prune",
				"stash -q", "stash pop -q", "pack-refs --all", "repack -adq", "commit -q --allow-empty -m loose", "commit-graph write --reachable", "multi-pack-index write",
				"reflog expire --expire=now --all", "gc -q --prune=now", "config core.editor true", "status", "fsck", "init -q --template=",
			} {
				if strings.HasPrefix(line, "add") || strings.HasPrefix(line, "stash -q") {
					w.edit()
				}
				before := look()
				w.git(strings.Fields(line)...)
				if before.touched(look(), func(path string, _ note) bool { t.Log(path); return true }) {
					t.Errorf("git %s looks like a denial", line)
				}
			}
		})
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	for _, test := range []struct {
		name string
		do   func() error
		want bool
	}{
		{"nothing", func() error { return nil }, false},
		{"another mode", func() error { return os.Chmod(file, 0400) }, true},
		{"the same mode", func() error { return os.Chmod(file, 0600) }, true},
		{"written", func() error { return os.WriteFile(file, []byte("two"), 0600) }, false},
		{"replaced", func() error {
			return errors.Join(os.WriteFile(file+".new", []byte("two"), 0600), os.Rename(file+".new", file))
		}, false},
		{"linked", func() error { return os.Link(file, file+".link") }, false},
		{"aged", func() error { return os.Chtimes(file, time.Unix(1, 0), time.Unix(1, 0)) }, false},
		{"gone", func() error { return os.Remove(file) }, false},
	} {
		must(t, errors.Join(os.RemoveAll(file), os.RemoveAll(file+".link")))
		put(t, file, "one")
		before, after := notes{}, notes{}
		before.look(file, filepath.Join(dir, "missing"))
		must(t, test.do())
		after.look(file)
		if got := before.touched(after, nil); got != test.want {
			t.Errorf("%s: took it for a denial: %v", test.name, got)
		}
		if before.touched(after, func(string, note) bool { return false }) {
			t.Errorf("%s: counts although it does not", test.name)
		}
	}
}
