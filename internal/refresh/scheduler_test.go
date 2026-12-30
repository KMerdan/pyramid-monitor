package refresh

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"golang.org/x/sys/unix"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, path, value string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte(value), 0600))
}

func git(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{"-c", "core.hooksPath=/dev/null",
		"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	must(t, cmd.Run())
}

func fixture(t *testing.T) (*store.Store, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	state := filepath.Join(base, "state")
	must(t, os.Mkdir(state, 0700))
	db, err := store.Open(t.Context(), state)
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	return db, base
}

func plain(t *testing.T, db *store.Store, root string) *store.Registration {
	t.Helper()
	must(t, os.MkdirAll(filepath.Join(root, "meta"), 0700))
	reg, err := db.Register(t.Context(), store.Project{Root: root, Metadata: "meta", Plain: true})
	must(t, err)
	return reg
}

func pool[T any](t *testing.T, cfg Config) *Scheduler[T] {
	t.Helper()
	s, err := New[T](cfg)
	must(t, err)
	t.Cleanup(s.Close)
	return s
}

func get[T any](t *testing.T, h *Binding[T]) Snapshot[T] {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	snap, err := h.Snapshot(ctx)
	must(t, err)
	return snap
}

func wait(t *testing.T, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for publication")
	}
}

func settled[T any](t *testing.T, s *Scheduler[T], held int) {
	t.Helper()
	start := time.Now()
	for {
		st := s.Stats()
		if st.Running == held && st.Queued == 0 {
			return
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("queue did not drain: %+v", st)
		}
		time.Sleep(time.Millisecond)
	}
}

func cpu(t *testing.T) time.Duration {
	var r unix.Rusage
	must(t, unix.Getrusage(unix.RUSAGE_SELF, &r))
	return time.Duration(r.Utime.Nano() + r.Stime.Nano())
}

func TestSixWorktrees(t *testing.T) {
	db, base := fixture(t)
	var regs [6]*store.Registration
	main := filepath.Join(base, "primary")
	put(t, filepath.Join(main, "source"), "initial")
	git(t, main, "init", "-q", "--template=", "--initial-branch=main")
	git(t, main, "add", "source")
	git(t, main, "commit", "-qm", "initial")
	for i := range regs {
		root := main
		if i > 0 {
			root = filepath.Join(base, fmt.Sprintf("linked-%d", i))
			git(t, main, "worktree", "add", "-q", "--detach", root, "HEAD")
		}
		reg, err := db.Register(t.Context(), store.Project{Root: root})
		must(t, err)
		regs[i] = reg
	}

	s := pool[string](t, Config{Workers: 2, Interval: time.Hour, PollOnly: true})
	var handles [6]*Binding[string]
	var calls, active [6]atomic.Int32
	var entered [2]chan struct{}
	entered[0], entered[1] = make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	begin := cpu(t)
	for i, reg := range regs {
		h, err := s.Add(reg, Inputs{}, func(ctx context.Context, _ Changes, _ *string) (string, error) {
			n := calls[i].Add(1)
			if active[i].Add(1) != 1 {
				t.Error("overlapping same-binding reads")
			}
			defer active[i].Add(-1)
			data, err := os.ReadFile(filepath.Join(reg.Root(), "source"))
			if i < 2 && n == 1 {
				close(entered[i])
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-release:
					if i == 0 {
						<-ctx.Done()
						return "", ctx.Err()
					}
				}
			}
			return string(data), err
		})
		must(t, err)
		handles[i] = h
		if i < 2 {
			wait(t, entered[i])
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := handles[0].Snapshot(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled client got %v", err)
	}

	var wg sync.WaitGroup
	var latency [4]time.Duration
	var start time.Time
	for i := 2; i < 6; i++ {
		for client := range 3 {
			wg.Go(func() {
				snap, err := handles[i].Snapshot(t.Context())
				if err != nil || snap.Stale || snap.Value != "initial" {
					t.Errorf("unaffected worktree %d failed: %v", i, err)
				}
				if client == 0 {
					latency[i-2] = time.Since(start)
				}
			})
		}
	}
	for i := range 100 {
		put(t, filepath.Join(regs[1].Root(), "source"), fmt.Sprint(i))
		for range 100 {
			handles[1].Hint()
		}
	}
	if st := s.Stats(); st.Running != 2 || st.Queued != 4 {
		t.Fatalf("unbounded pending work: %+v", st)
	}
	start = time.Now()
	close(release)
	wg.Wait()
	settled(t, s, 1)
	if got := get(t, handles[1]); got.Value != "99" || got.Stale {
		t.Fatal("accepted obsolete in-flight data")
	}
	for _, h := range handles[1:] {
		for range 100 {
			h.Hint()
		}
	}
	settled(t, s, 1)
	var counts [6]int32
	for i := range calls {
		counts[i] = calls[i].Load()
	}
	st := s.Stats()
	if counts != [6]int32{1, 2, 1, 1, 1, 1} || st.PeakRunning != 2 || st.PeakQueued > 6 {
		t.Fatalf("counts %v stats %+v", counts, st)
	}
	t.Logf("reads %v, peak workers %d, peak queue %d, release-to-client latencies %v, process CPU %v",
		counts, st.PeakRunning, st.PeakQueued, latency, cpu(t)-begin)
	handles[0].Close()
	settled(t, s, 0)
}

func TestStaleRecoveryAndMeter(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
	meter := filepath.Join(base, "ledger")
	var fail atomic.Bool
	var reads, native atomic.Int32
	h, err := s.Add(reg, Inputs{MeterDir: meter}, func(_ context.Context, changed Changes, prev *int) (int, error) {
		reads.Add(1)
		if changed.Pyramid() {
			native.Add(1)
		} else if !changed.Meter || prev == nil {
			t.Error("missing previous result for meter-only read")
		}
		if fail.Load() {
			return 999, errors.New("failed read")
		}
		if prev != nil {
			return *prev + 1, nil
		}
		return 1, nil
	})
	must(t, err)
	first, other := get(t, h), get(t, h)
	if first != other || first.Cursor == "" || first.CheckedAt.IsZero() || first.Stale {
		t.Fatal("clients did not share the first publication")
	}
	put(t, filepath.Join(meter, "one"), "counter")
	h.Hint()
	wait(t, first.Changed)
	second := get(t, h)
	if native.Load() != 1 || second.Cursor == first.Cursor || second.Value != 2 {
		t.Fatal("ledger creation repeated a native read or missed publication")
	}

	fail.Store(true)
	put(t, filepath.Join(reg.Root(), "src", "gated"), "new source")
	h.Hint()
	wait(t, second.Changed)
	stale := get(t, h)
	if !stale.Stale || stale.CheckedAt != second.CheckedAt || stale.StaleSince.Before(stale.CheckedAt) ||
		stale.Value != second.Value || stale.Cursor == second.Cursor {
		t.Fatal("failed read lost last-good data or timestamp")
	}
	h.Hint()
	settled(t, s, 0)
	if got := get(t, h); got != stale {
		t.Fatal("repeated failure churned the stale publication")
	}
	fail.Store(false)
	h.Hint()
	wait(t, stale.Changed)
	if got := get(t, h); got.Value != 3 || got.Stale || !got.StaleSince.IsZero() || reads.Load() != 5 {
		t.Fatal("same source did not recover after failure")
	}
}

// Only the source's own report of an unfinished change asks for a repair. The
// flag follows the latest attempt and never survives a successful one.
func TestRecoveryFollowsTheLatestFailure(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	var notes []string
	s := pool[int](t, Config{Workers: 1, Interval: time.Hour, PollOnly: true, Notice: func(grant, reason string) {
		if grant != reg.ID() {
			t.Error("reported another grant")
		}
		notes = append(notes, reason)
	}})
	cut := fmt.Errorf("%w, private detail", pyramid.ErrRecovery)
	var fail atomic.Pointer[error]
	set := func(err error) { fail.Store(&err) }
	set(cut)
	reads := 0
	h, err := s.Add(reg, Inputs{}, func(context.Context, Changes, *int) (int, error) {
		reads++
		return reads, *fail.Load()
	})
	must(t, err)
	settled(t, s, 0)
	if snap, err := h.Snapshot(t.Context()); !errors.Is(err, ErrUnavailable) || snap != (Snapshot[int]{}) {
		t.Fatal("reported a repair without any reading to explain", err)
	}
	next := func(err error) Snapshot[int] {
		t.Helper()
		set(err)
		put(t, filepath.Join(reg.Root(), "source"), fmt.Sprint(reads))
		h.Hint()
		settled(t, s, 0)
		return get(t, h)
	}
	good := next(nil)
	if good.Stale || good.Recovery {
		t.Fatal("current reading asks for a repair")
	}
	var last Snapshot[int]
	for i, step := range []struct {
		err     error
		want    bool
		renewed bool
	}{{pyramid.ErrBusy, false, true}, {cut, true, true}, {cut, true, false}, {pyramid.ErrUnlocked, false, true},
		{pyramid.ErrScope, false, false}, {cut, true, true}, {errors.New("open /PRIVATE: denied"), false, true}, {cut, true, true}} {
		prior := get(t, h)
		last = next(step.err)
		if !last.Stale || last.Recovery != step.want || last.Value != good.Value || last.CheckedAt != good.CheckedAt || (last.Cursor != prior.Cursor) != step.renewed {
			t.Fatalf("step %d: %+v", i, last)
		}
		if i > 0 && last.StaleSince != prior.StaleSince {
			t.Fatal("restarted the stale period")
		}
	}
	if got := next(nil); got.Stale || got.Recovery || !got.StaleSince.IsZero() || got.Cursor == last.Cursor {
		t.Fatal("kept the request after a successful read")
	}
	s.Close()
	want := []string{pyramid.ErrRecovery.Error(), "", pyramid.ErrRecovery.Error(), pyramid.ErrUnlocked.Error(), pyramid.ErrRecovery.Error(), ""}
	if !slices.Equal(notes, want) {
		t.Fatalf("unexpected notices %q", notes)
	}
}

func TestPassingFailuresStayQuiet(t *testing.T) {
	db, base := fixture(t)
	var notes []string
	s := pool[int](t, Config{Interval: time.Hour, PollOnly: true, Notice: func(_, reason string) { notes = append(notes, reason) }})
	h := &Binding[int]{s: s, reg: plain(t, db, filepath.Join(base, "project")), ctx: t.Context()}
	for _, err := range []error{errMoved, pyramid.ErrBusy, pyramid.ErrChanged, pyramid.ErrInvalid, pyramid.ErrScope, context.DeadlineExceeded, nil} {
		h.notice(err)
	}
	if len(notes) != 0 {
		t.Fatalf("reported an ordinary commit: %q", notes)
	}
	h.notice(pyramid.ErrBusy)
	h.failing = time.Now().Add(-noticeDelay)
	h.notice(pyramid.ErrBusy)
	h.notice(errMoved)
	h.notice(&os.PathError{Op: "open", Path: "/PRIVATE", Err: os.ErrPermission})
	h.notice(nil)
	if want := []string{pyramid.ErrBusy.Error(), errMoved.Error(), "local source cannot be read", ""}; !slices.Equal(notes, want) {
		t.Fatalf("unexpected notices %q", notes)
	}
}

func TestRevocationAndLateGeneration(t *testing.T) {
	db, base := fixture(t)
	root := filepath.Join(base, "project")
	reg := plain(t, db, root)
	s := pool[string](t, Config{Workers: 2, Interval: time.Hour})
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseLate := func() { once.Do(func() { close(release) }) }
	defer releaseLate()
	read := func(ctx context.Context, _ Changes, _ *string) (string, error) {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		<-release
		return "retired", nil // deliberately late response
	}
	old, err := s.Add(reg, Inputs{}, read)
	must(t, err)
	wait(t, entered)
	if _, err := s.Add(reg, Inputs{}, read); !errors.Is(err, store.ErrScope) {
		t.Fatal("accepted duplicate active binding")
	}
	must(t, db.Revoke(t.Context(), reg.ID()))
	wait(t, cancelled)
	reg = plain(t, db, root)
	next, err := s.Add(reg, Inputs{}, func(context.Context, Changes, *string) (string, error) {
		return "current", nil
	})
	must(t, err)
	fresh := get(t, next)
	releaseLate()
	settled(t, s, 0)
	if _, err := old.Snapshot(t.Context()); !errors.Is(err, store.ErrScope) {
		t.Fatal("retired handle exposed an obsolete result")
	}
	if got := get(t, next); got != fresh || got.Value != "current" {
		t.Fatal("late result overwrote replacement")
	}
	must(t, os.Rename(root, filepath.Join(base, "prior")))
	must(t, os.MkdirAll(filepath.Join(root, "meta"), 0700))
	if _, err := next.Snapshot(t.Context()); !errors.Is(err, store.ErrScope) {
		t.Fatal("served a cached snapshot to a replaced checkout")
	}
	wait(t, fresh.Changed)
}

func TestCommitAfterValidation(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	s := pool[string](t, Config{Interval: time.Hour, PollOnly: true})
	file := filepath.Join(reg.Root(), "source")
	put(t, file, "old")
	var reads, commits atomic.Int32
	h, err := s.AddWithCommit(reg, Inputs{}, func(ctx context.Context, _ Changes, _ *string) (string, error) {
		data, err := os.ReadFile(file)
		if reads.Add(1) == 1 {
			// Simulate an external writer racing the adapter.
			if err := os.WriteFile(file, []byte("current"), 0600); err != nil {
				return "", err
			}
		}
		return string(data), err
	}, func(ctx context.Context, value *string) error {
		if s.Stats().Running != 1 || *value != "current" {
			t.Error("handed an obsolete candidate to the sink")
		}
		if commits.Add(1) == 1 {
			return errors.New("sink temporarily unavailable")
		}
		*value += " committed"
		return reg.Check(ctx)
	})
	must(t, err)
	settled(t, s, 0)
	if _, err := h.Snapshot(t.Context()); !errors.Is(err, ErrUnavailable) || reads.Load() != 2 || commits.Load() != 1 {
		t.Fatal("published before successful commit")
	}
	h.Hint()
	settled(t, s, 0)
	if get(t, h).Value != "current committed" || commits.Load() != 2 {
		t.Fatal("commit not retried or result not shared")
	}
	h.Hint()
	settled(t, s, 0)
	if commits.Load() != 2 {
		t.Fatal("unchanged input repeated a commit")
	}
}
