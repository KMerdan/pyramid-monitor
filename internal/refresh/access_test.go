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

func deny(t *testing.T, path string) (restore func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	info, err := os.Lstat(path)
	must(t, err)
	restore = func() { must(t, os.Chmod(path, info.Mode())) }
	t.Cleanup(func() { os.Chmod(path, info.Mode()) })
	must(t, os.Chmod(path, 0))
	return restore
}

// A lasting denial takes the reading away. Neither the end of the denial nor a
// different failure after it brings the old one back.
func TestDenialWithdrawsTheReading(t *testing.T) {
	db, base := fixture(t)
	parent := filepath.Join(base, "parent")
	root := filepath.Join(parent, "project")
	put(t, filepath.Join(root, "meta/events/deeper/one"), "")
	put(t, filepath.Join(root, "src/deeper/one"), "")
	put(t, filepath.Join(base, "ledger/one"), "")
	reg := plain(t, db, root)
	s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
	var reads atomic.Int32
	var fail atomic.Pointer[error]
	h, err := s.Add(reg, Inputs{MeterDir: filepath.Join(base, "ledger")}, func(_ context.Context, _ Changes, prev *int) (int, error) {
		if err := fail.Load(); err != nil {
			return 0, *err
		}
		if prev != nil {
			return 0, errors.New("built on a reading that should be gone")
		}
		return int(reads.Add(1)), nil
	})
	must(t, err)
	poll := func() { h.Hint(); settled(t, s, 0) }
	gone := func(what string) {
		t.Helper()
		if snap, err := h.Snapshot(t.Context()); err == nil || errors.Is(err, store.ErrScope) || snap.CheckedAt != (time.Time{}) || snap.Recovery {
			t.Fatalf("%s: got %+v, %v", what, snap, err)
		}
	}
	for _, path := range []string{parent, "", "meta", "meta/events", "meta/events/deeper", "src", "src/deeper"} {
		if path != parent {
			path = filepath.Join(root, path)
		}
		first, count := get(t, h), reg.Denials()
		restore := deny(t, path)
		poll()
		gone(path)
		if reg.Denials() == count {
			t.Fatalf("%s: a reply on its way would not notice", path)
		}
		wait(t, first.Changed)
		poll()
		gone(path + " again")
		restore()
		busy := error(pyramid.ErrBusy)
		fail.Store(&busy)
		poll()
		gone(path + " and then a busy project")
		fail.Store(nil)
		poll()
		if next := get(t, h); next.Value != first.Value+1 || next.Stale || next.Cursor == first.Cursor || !next.CheckedAt.After(first.CheckedAt) {
			t.Fatalf("%s: no new reading %+v", path, next)
		}
	}
	// The ledger belongs to somebody else. Its loss says nothing here.
	first := get(t, h)
	restore := deny(t, filepath.Join(base, "ledger"))
	poll()
	if snap := get(t, h); !snap.Stale || snap.Value != first.Value {
		t.Fatalf("a denied ledger gave %+v", snap)
	}
	restore()
}

// A client can meet a denial that is over before the next poll and that no
// stamp shows. The readings of the time before it are void all the same.
func TestDenialBetweenPolls(t *testing.T) {
	db, base := fixture(t)
	parent := filepath.Join(base, "parent")
	reg := plain(t, db, filepath.Join(parent, "project"))
	s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
	var reads atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	h, err := s.Add(reg, Inputs{}, func(context.Context, Changes, *int) (int, error) {
		n := int(reads.Add(1))
		if n == 3 {
			close(entered)
			<-release
		}
		return n, nil
	})
	must(t, err)
	lose := func() {
		t.Helper()
		restore := deny(t, parent)
		if _, err := h.Snapshot(t.Context()); !errors.Is(err, store.ErrAccess) {
			t.Fatalf("denied project gave %v", err)
		}
		restore()
	}
	first := get(t, h)
	lose()
	second := get(t, h)
	if second.Value != 2 || second.Cursor == first.Cursor || second.Stale {
		t.Fatalf("showed %+v after a denial", second)
	}
	wait(t, first.Changed)

	// The same with a reply that was already on its way.
	put(t, filepath.Join(reg.Root(), "source"), "edited")
	h.Hint()
	wait(t, entered)
	lose()
	close(release)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		snap, err := h.Snapshot(t.Context())
		if err == nil && snap.Value == 4 && !snap.Stale {
			break
		}
		if err == nil || !errors.Is(err, ErrUnavailable) || time.Now().After(end) {
			t.Fatalf("published a late reply: %+v, %v", snap, err)
		}
	}
	settled(t, s, 0)
	if reads.Load() != 4 {
		t.Fatalf("read %d times", reads.Load())
	}
}

// An idle client hears of a denial that somebody else met, without a request
// of its own and long before the next pass.
func TestDenialReachesIdleClients(t *testing.T) {
	db, base := fixture(t)
	parent := filepath.Join(base, "parent")
	reg := plain(t, db, filepath.Join(parent, "project"))
	s := pool[int](t, Config{Interval: time.Hour})
	var reads atomic.Int32
	h, err := s.Add(reg, Inputs{}, func(context.Context, Changes, *int) (int, error) { return int(reads.Add(1)), nil })
	must(t, err)
	first := get(t, h)
	settled(t, s, 0)
	restore := deny(t, parent)
	if err := reg.Check(t.Context()); !errors.Is(err, store.ErrAccess) {
		t.Fatalf("denied project gave %v", err)
	}
	wait(t, first.Changed)
	restore()
	h.Hint()
	settled(t, s, 0)
	if next := get(t, h); next.Value == first.Value || next.Stale {
		t.Fatalf("no new reading: %+v", next)
	}
}
