package refresh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func TestReconcileAndRearm(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"OS notification only", Config{Interval: time.Hour}},
		{"all notifications dropped", Config{Interval: 100 * time.Millisecond, PollOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, base := fixture(t)
			reg := plain(t, db, filepath.Join(base, "project"))
			dir := filepath.Join(reg.Root(), "src")
			file := filepath.Join(dir, "gated")
			put(t, file, "one")
			s := pool[string](t, tc.cfg)
			h, err := s.Add(reg, Inputs{}, func(_ context.Context, changes Changes, _ *string) (string, error) {
				if !changes.Source {
					t.Error("source invalidation missing")
				}
				data, err := os.ReadFile(file)
				return string(data), err
			})
			must(t, err)
			snap := get(t, h)
			expect := func(want string) {
				t.Helper()
				deadline := time.After(5 * time.Second)
				for {
					select {
					case <-snap.Changed:
						snap = get(t, h)
						if !snap.Stale && snap.Value == want {
							return
						}
					case <-deadline:
						t.Fatalf("missed source change to %q", want)
					}
				}
			}
			// Same size and original mtime, no graph or checkpoint publication.
			old, err := os.Stat(file)
			must(t, err)
			put(t, file, "two")
			must(t, os.Chtimes(file, old.ModTime(), old.ModTime()))
			expect("two")
			tmp := filepath.Join(base, "tmp")
			put(t, tmp, "three")
			must(t, os.Rename(tmp, file))
			expect("three")
			replacement := filepath.Join(base, "replacement")
			put(t, filepath.Join(replacement, "gated"), "four")
			must(t, os.Rename(dir, filepath.Join(base, "prior")))
			must(t, os.Rename(replacement, dir))
			expect("four")
			put(t, file, "five")
			expect("five")
		})
	}
}

func TestGitWithoutGraph(t *testing.T) {
	db, base := fixture(t)
	root := filepath.Join(base, "project")
	put(t, filepath.Join(root, "source"), "initial")
	git(t, root, "init", "-q", "--template=", "--initial-branch=main")
	git(t, root, "add", "source")
	git(t, root, "commit", "-qm", "initial")
	reg, err := db.Register(t.Context(), store.Project{Root: root})
	must(t, err)
	s := pool[Changes](t, Config{PollOnly: true, Interval: time.Hour})
	h, err := s.Add(reg, Inputs{}, func(_ context.Context, c Changes, _ *Changes) (Changes, error) { return c, nil })
	must(t, err)
	snap := get(t, h)
	for _, move := range [][]string{{"checkout", "-q", "-b", "next"}, {"commit", "--allow-empty", "-qm", "move HEAD"}} {
		git(t, root, move...)
		h.Hint()
		wait(t, snap.Changed)
		snap = get(t, h)
		if snap.Stale || snap.Value != (Changes{Git: true}) {
			t.Fatalf("did not isolate Git move: %+v", snap.Value)
		}
	}
}

// Core keeps one store of model requests for all projects, next to a usage
// database that every command writes. Only the store concerns a reading, and
// no reading may depend on it being there or readable.
func TestActivityStore(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	dir := filepath.Join(base, "usage")
	file := filepath.Join(dir, "model-activity.sqlite3")
	s := pool[Changes](t, Config{PollOnly: true, Interval: time.Hour})
	var calls atomic.Int32
	h, err := s.Add(reg, Inputs{ActivityDir: dir}, func(_ context.Context, c Changes, _ *Changes) (Changes, error) { calls.Add(1); return c, nil })
	must(t, err)
	snap := get(t, h)
	if !snap.Value.Activity {
		t.Fatal("first reading left it out")
	}
	for _, step := range []struct {
		name string
		do   func()
		read bool
	}{
		{"unrelated", func() { put(t, filepath.Join(dir, "usage.sqlite3"), "one") }, false},
		{"unrelated again", func() { put(t, filepath.Join(dir, "usage.sqlite3"), "two") }, false},
		{"created", func() { put(t, file, "one") }, true},
		{"written", func() { put(t, file, "two") }, true},
		{"idle", func() {}, false},
		{"journal", func() { put(t, file+"-journal", "") }, true},
		{"log", func() { put(t, file+"-wal", "") }, true},
		{"unreadable", func() { must(t, os.Chmod(file, 0)) }, true},
		{"gone", func() { must(t, os.RemoveAll(dir)) }, true},
	} {
		before := calls.Load()
		step.do()
		h.Hint()
		settled(t, s, 0)
		next := get(t, h)
		if next.Stale || step.read != (calls.Load() > before) || step.read && next.Value != (Changes{Activity: true}) {
			t.Fatalf("%s: %+v after %d reads", step.name, next.Value, calls.Load()-before)
		}
	}
}

func TestScopeAndFirstFailure(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
	var calls atomic.Int32
	read := func(_ context.Context, c Changes, prev *int) (int, error) {
		if prev != nil || !c.Source {
			t.Error("failed first attempt became a cached success")
		}
		if calls.Add(1) == 1 {
			return 99, errors.New("invalid source")
		}
		return 1, nil
	}
	for _, path := range []string{"relative", base, filepath.Join(reg.Root(), "ledger")} {
		for _, in := range []Inputs{{MeterDir: path}, {ActivityDir: path}} {
			if _, err := s.Add(reg, in, read); !errors.Is(err, store.ErrScope) {
				t.Fatal("unsafe meter configuration accepted")
			}
		}
	}
	external := filepath.Join(base, "other")
	put(t, filepath.Join(external, "source"), "one")
	must(t, os.Symlink(external, filepath.Join(reg.Root(), "link")))
	h, err := s.Add(reg, Inputs{}, read)
	must(t, err)
	if got, err := h.Snapshot(t.Context()); !errors.Is(err, ErrUnavailable) || got.Value != 0 {
		t.Fatal("served failed initial result")
	}
	h.Hint()
	settled(t, s, 0)
	current := get(t, h)
	put(t, filepath.Join(external, "source"), "two")
	h.Hint()
	settled(t, s, 0)
	if got := get(t, h); got != current || got.Value != 1 || calls.Load() != 2 {
		t.Fatal("followed a worktree link or reused a failed result")
	}
	s.Close()
	wait(t, current.Changed)
	if _, err := s.Add(reg, Inputs{}, read); !errors.Is(err, store.ErrScope) {
		t.Fatal("admitted work after shutdown")
	}
}

func TestDeadlineDoesNotStrandQueue(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "blocked"))
	other := plain(t, db, filepath.Join(base, "other"))
	s := pool[int](t, Config{Workers: 1, Timeout: 200 * time.Millisecond, Interval: time.Hour, PollOnly: true})
	blocked, err := s.Add(reg, Inputs{}, func(ctx context.Context, _ Changes, _ *int) (int, error) {
		<-ctx.Done()
		return 99, nil
	})
	must(t, err)
	ready, err := s.Add(other, Inputs{}, func(context.Context, Changes, *int) (int, error) { return 1, nil })
	must(t, err)
	if _, err := blocked.Snapshot(t.Context()); !errors.Is(err, ErrUnavailable) || get(t, ready).Value != 1 {
		t.Fatal("timed out result published or queue stalled")
	}
}

// The adapter notices the other plan first. The earlier reading must not stay
// behind as an old one of the plan that is there now.
func TestPlanRotatedWhileReading(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	publish := func(created string) {
		put(t, filepath.Join(reg.Root(), ".pyramid", "project.json"), `{"schema":"pyramid-project-v1","format_version":3,"plan_id":"same","created_at":"`+created+`"}`)
	}
	publish("a")
	s := pool[string](t, Config{Interval: time.Hour, PollOnly: true})
	next := ""
	h, err := s.Add(reg, Inputs{CheckpointDir: filepath.Join(base, "checkpoints")}, func(context.Context, Changes, *string) (string, error) {
		if next != "" {
			publish(next)
			return "", pyramid.ErrChanged
		}
		return "first", nil
	})
	must(t, err)
	// The same plan published something. Its reading is old but still its own.
	first := get(t, h)
	put(t, filepath.Join(reg.Root(), "source"), "edited")
	next = "a"
	h.Hint()
	settled(t, s, 0)
	if got := get(t, h); !got.Stale || got.Value != "first" || got.CheckedAt != first.CheckedAt {
		t.Fatalf("lost the plan's own reading %+v", got)
	}
	put(t, filepath.Join(reg.Root(), "source"), "edited again")
	next = "b"
	h.Hint()
	settled(t, s, 0)
	if got, err := h.Snapshot(t.Context()); !errors.Is(err, ErrUnavailable) || got.Value != "" {
		t.Fatalf("kept the earlier plan's reading %+v %v", got, err)
	}
}

func TestRotatedPlanWithdrawsPriorSuccessBeforeReading(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	project := filepath.Join(reg.Root(), ".pyramid", "project.json")
	publish := func(created string) {
		put(t, project, `{"schema":"pyramid-project-v1","format_version":3,"plan_id":"same","created_at":"`+created+`"}`)
	}
	publish("a")
	s := pool[string](t, Config{Interval: time.Hour, PollOnly: true})
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	h, err := s.Add(reg, Inputs{CheckpointDir: filepath.Join(base, "checkpoints")}, func(ctx context.Context, c Changes, prev *string) (string, error) {
		if prev != nil || !c.Checkpoint {
			t.Error("reused the previous plan")
		}
		switch calls.Add(1) {
		case 1:
			return "first", nil
		case 2:
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return "", errors.New("unreadable replacement")
		default:
			return "second", nil
		}
	})
	must(t, err)
	old := get(t, h)
	publish("b")
	h.Hint()
	wait(t, started)
	wait(t, old.Changed)
	close(release)
	settled(t, s, 0)
	if got, err := h.Snapshot(t.Context()); !errors.Is(err, ErrUnavailable) || got.Value != "" {
		t.Fatal("served a stale previous plan")
	}
	h.Hint()
	settled(t, s, 0)
	if got := get(t, h); got.Value != "second" || got.Stale || got.Cursor == old.Cursor {
		t.Fatal("did not resume on new plan")
	}
}
