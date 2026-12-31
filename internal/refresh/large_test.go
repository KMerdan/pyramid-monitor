package refresh

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"golang.org/x/sys/unix"
)

// Cross a directory batch and run out of watches before the dependency.
// Its file must still participate in the stamp, even with a restored mtime.
func TestBatchedInventory(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	const width = 1030
	for i := range width {
		put(t, filepath.Join(root, fmt.Sprint(i)), "")
	}
	dep := filepath.Join(root, "node_modules", "pkg", "index.js")
	put(t, dep, "one")
	const count = width + 3
	f := inventory{ctx: t.Context(), budget: maxTargets, note: func(string, *unix.Stat_t) {}}
	var first, next [32]byte
	if err := f.scan(root, &first, count-1, nil); !errors.Is(err, pyramid.ErrLimit) {
		t.Fatalf("entry limit: %v", err)
	}
	f.targets = nil
	must(t, f.scan(root, &first, count, nil))
	if len(f.targets) != maxTargets || f.entries != count {
		t.Fatalf("%d watches, %d entries", len(f.targets), f.entries)
	}
	must(t, f.scan(root, &next, count, nil))
	if next != first {
		t.Fatal("stamp depends on watch capacity")
	}
	old, err := os.Stat(dep)
	must(t, err)
	put(t, dep, "two")
	must(t, os.Chtimes(dep, old.ModTime(), old.ModTime()))
	must(t, f.scan(root, &next, count, nil))
	if next == first {
		t.Fatal("missed deep dependency edit")
	}
	ctx, cancel := context.WithCancel(t.Context())
	f.ctx = ctx
	f.note = func(string, *unix.Stat_t) { cancel() }
	if err := f.scan(root, &next, count, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan: %v", err)
	}
}

func TestLargeSweepInterval(t *testing.T) {
	start := time.Now()
	if !sweepAfter(100_000, start, start.Add(time.Second)).IsZero() {
		t.Fatal("delayed an ordinary checkout")
	}
	for _, cost := range []time.Duration{time.Second, 10 * time.Second} {
		end := start.Add(cost)
		if wait := sweepAfter(100_001, start, end).Sub(end); wait != min(20*cost, 2*time.Minute) {
			t.Fatalf("after %v, wait %v", cost, wait)
		}
	}
}

func TestLargeSweepStillChecksPublication(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	file := filepath.Join(reg.Root(), "src", "nested")
	put(t, file, "one")
	meta := filepath.Join(reg.Root(), ".pyramid", "state")
	put(t, meta, "v1")
	s := pool[Changes](t, Config{PollOnly: true, Interval: time.Hour})
	h, err := s.Add(reg, Inputs{}, func(_ context.Context, c Changes, _ *Changes) (Changes, error) { return c, nil })
	must(t, err)
	first := get(t, h)
	// Stand in for the cost of a large sweep without creating 100,001 files.
	deferSweep := func() {
		settled(t, s, 0)
		s.mu.Lock()
		h.sourceAfter = time.Now().Add(time.Minute)
		s.mu.Unlock()
	}
	check := func() Snapshot[Changes] {
		h.tick()
		settled(t, s, 0)
		return get(t, h)
	}
	deferSweep()
	put(t, file, "two")
	if snap := check(); snap != first {
		t.Fatal("idle timer performed another source sweep")
	}
	put(t, meta, "v2")
	if snap := check(); snap.Stale || !snap.Value.Publication || !snap.Value.Source || snap.Cursor == first.Cursor {
		t.Fatal("publication failed to trigger full before/after probes")
	}
	deferSweep()
	put(t, file, "three")
	h.Hint()
	settled(t, s, 0)
	hinted := get(t, h)
	if hinted.Stale || hinted.Value != (Changes{Source: true}) {
		t.Fatal("hint was delayed")
	}
	put(t, file, "four")
	s.mu.Lock()
	h.sourceAfter = time.Now().Add(-time.Second)
	s.mu.Unlock()
	if snap := check(); snap.Stale || snap.Value != (Changes{Source: true}) || snap.Cursor == hinted.Cursor {
		t.Fatal("due sweep missed a source change")
	}
}

func TestLargeSweepDirectoryAccess(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	dir := filepath.Join(reg.Root(), "src", "deep")
	put(t, filepath.Join(dir, "source"), "one")
	s := pool[int](t, Config{PollOnly: true, Interval: time.Hour})
	h, err := s.Add(reg, Inputs{}, func(_ context.Context, c Changes, prev *int) (int, error) {
		if prev != nil {
			t.Error("read reused withdrawn value")
		}
		return 1, nil
	})
	must(t, err)
	for _, path := range []string{dir, filepath.Dir(dir)} {
		before := get(t, h)
		settled(t, s, 0)
		s.mu.Lock()
		h.sourceAfter = time.Now().Add(time.Minute)
		s.mu.Unlock()
		restore := deny(t, path)
		h.tick()
		settled(t, s, 0)
		if _, err := h.Snapshot(t.Context()); err == nil {
			t.Fatal("still served a denied directory")
		}
		restore()
		h.tick()
		settled(t, s, 0)
		if next := get(t, h); next.Stale || next.Cursor == before.Cursor {
			t.Fatal("failed to recover")
		}
	}
}

// The timer cannot occupy the follow-up slot. An actual event must upgrade
// even a timer request that is already waiting behind another project.
func TestTimerAndHint(t *testing.T) {
	s := &Scheduler[int]{}
	s.ready = sync.NewCond(&s.mu)
	h := &Binding[int]{s: s, ctx: t.Context()}
	h.tick()
	h.tick()
	if !h.timerOnly || len(s.queue) != 1 {
		t.Fatal("duplicate timer request")
	}
	h.Hint()
	h.tick()
	if h.timerOnly || len(s.queue) != 1 {
		t.Fatal("lost full check while queued")
	}
	s.queue = nil
	h.queued, h.running = false, true
	h.tick()
	if h.pending {
		t.Fatal("timer queued a follow-up during a sweep")
	}
	h.Hint()
	if !h.pending {
		t.Fatal("lost in-flight hint")
	}
}

func TestDirectoryReplacement(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	dir := filepath.Join(root, "src")
	put(t, filepath.Join(dir, "deep", "source"), "one")
	f := inventory{ctx: t.Context(), dirs: []directory{}, note: func(string, *unix.Stat_t) {}}
	var stamp [32]byte
	must(t, f.scan(root, &stamp, maxSourceEntries, nil))
	same, err := unchangedDirs(t.Context(), f.dirs)
	must(t, err)
	if !same {
		t.Fatal("stable directory list changed")
	}
	// Force the check past the parent to exercise O_NOFOLLOW on the child.
	old := filepath.Join(root, "moved")
	must(t, os.Rename(dir, old))
	must(t, os.Symlink(old, dir))
	var st unix.Stat_t
	must(t, unix.Lstat(root, &st))
	f.dirs[0] = describe(root, 0, &st)
	same, err = unchangedDirs(t.Context(), f.dirs)
	must(t, err)
	if same {
		t.Fatal("accepted replacement symlink")
	}
}

func TestLargeSweepDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, stop := context.WithCancel(t.Context())
		defer stop()
		check := func(limit time.Duration, entries int) context.Context {
			ctx, cancel, ordinary := attemptContext(parent, limit)
			t.Cleanup(cancel)
			f := inventory{ordinary: ordinary}
			f.count(entries)
			return ctx
		}
		normal := check(0, ordinaryEntries)
		large := check(0, ordinaryEntries+1)
		explicit := check(time.Second, ordinaryEntries+1)
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if normal.Err() == nil || large.Err() != nil || explicit.Err() != context.DeadlineExceeded {
			t.Fatalf("ordinary %v, large %v, explicit %v", normal.Err(), large.Err(), explicit.Err())
		}
		time.Sleep(90 * time.Second)
		synctest.Wait()
		if large.Err() != context.DeadlineExceeded {
			t.Fatal("large scan has no hard deadline")
		}
		canceled := check(0, ordinaryEntries+1)
		stop()
		if canceled.Err() != context.Canceled {
			t.Fatal("lost shutdown during large scan")
		}
	})
}
