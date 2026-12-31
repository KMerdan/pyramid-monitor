package refresh

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// spoil takes a permission away, gives it back and also writes there, as a
// tool that works at the same time can do. That leaves no trace of the first.
func (w *watched) spoil(path string) {
	restore := w.deny(path)
	restore()
	w.touch(path)
}

// touch only writes. A directory gets a file that is gone again, and a file
// gives way to another one with the same content. An object stays and gets
// another time, which is all that Git does if it would write the same again.
func (w *watched) touch(path string) {
	info, err := os.Lstat(path)
	if err != nil {
		w.t.Error(err)
	} else if path == w.obj {
		err = os.Chtimes(path, time.Now(), time.Now())
	} else if info.IsDir() {
		temporary := filepath.Join(path, "tmp_obj_test")
		w.write(temporary, "")
		err = os.Remove(temporary)
	} else {
		var text []byte
		if text, err = os.ReadFile(path); err == nil {
			w.write(path+".lock", string(text))
			err = os.Rename(path+".lock", path)
		}
	}
	if err != nil {
		w.t.Error(err)
	}
}

// Core says that it was refused a file. By the time that anybody looks it is
// open again and has other content, so that nothing else tells of it. The word
// of Core counts all the same, at once and for the same grant. So does a
// failure that a denial may have caused. One of another kind beside the same
// write keeps the earlier reading as stale.
func TestReportedDenialBesideAWrite(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked %v", linked), func(t *testing.T) {
			t.Parallel()
			w := watch54(t, linked)
			s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
			var during func() error
			var h *Binding[int]
			reads, kept := 0, false
			h, err := s.Add(w.reg, w.in, func(ctx context.Context, _ Changes, prev *int) (int, error) {
				reads++
				if act := during; act != nil {
					during = nil
					return -reads, act()
				}
				kept = prev != nil
				if reads > 1 {
					if snap, err := h.Snapshot(ctx); kept != (err == nil && snap.Stale) || !kept && !errors.Is(err, ErrUnavailable) {
						t.Errorf("reading %d, stale %v, while the next read runs, %v", snap.Value, snap.Stale, err)
					}
				}
				return reads, nil
			})
			must(t, err)
			head := filepath.Join(w.own, strings.Repeat("a", 64)+".head")
			for _, path := range []string{filepath.Join(w.meta, "plan.json"), filepath.Join(w.meta, "project.json"), filepath.Join(w.meta, "events/one.json"), filepath.Join(w.meta, "events"), filepath.Join(w.root, "src/deeper"), head} {
				name := strings.TrimPrefix(path, filepath.Dir(w.parent))
				for _, failure := range []error{pyramid.ErrAccess, pyramid.ErrUnsure, pyramid.ErrInvalid, pyramid.ErrChanged, pyramid.ErrBusy} {
					before, count, denials := get(t, h), reads, w.reg.Denials()
					during = func() error { w.spoil(path); return failure }
					w.edit()
					h.Hint()
					settled(t, s, 0)
					if voids(failure) {
						if after := get(t, h); after.Value != reads || after.Stale || kept || reads-count != 2 || w.reg.Denials() == denials {
							t.Errorf("%s: %v gave reading %d, stale %v, after %d reads, kept the one of before: %v", name, failure, after.Value, after.Stale, reads-count, kept)
						}
						continue
					}
					if after := get(t, h); after.Value != before.Value || !after.Stale || after.CheckedAt != before.CheckedAt || reads-count != 1 || w.reg.Denials() != denials {
						t.Errorf("%s: %v gave reading %d, stale %v, after %d reads", name, failure, after.Value, after.Stale, reads-count)
					}
					h.Hint()
					settled(t, s, 0)
					if after := get(t, h); after.Value != reads || after.Stale || !kept {
						t.Errorf("%s: no new reading after %v, %+v", name, failure, after)
					}
				}
			}
		})
	}
}

// answer is what a snapshot says about the commit that the coverage of changed
// lines starts from.
type answer struct {
	read    int
	missing bool
}

func (a answer) LacksBaseline() bool { return a.missing }

// measured holds a binding whose reads run the given steps, one for each. The
// last step stays.
type measured struct {
	*watched
	s     *Scheduler[answer]
	h     *Binding[answer]
	steps []func() (missing bool)
	reads int
	shown []answer // while a read ran, unless stale
}

func measure(t *testing.T, linked bool, interval time.Duration, afterFirst ...func(*watched) bool) *measured {
	t.Helper()
	m := &measured{watched: watch54(t, linked), s: pool[answer](t, Config{Interval: interval, PollOnly: true})}
	m.steps = []func() bool{func() bool { return false }}
	for _, step := range afterFirst {
		m.steps = append(m.steps, func() bool { return step(m.watched) })
	}
	var err error
	m.h, err = m.s.Add(m.reg, m.in, func(ctx context.Context, _ Changes, prev *answer) (answer, error) {
		m.reads++
		if m.reads > 1 {
			if snap, err := m.h.Snapshot(ctx); err != nil {
				t.Error("took a reading away without a denial", err)
			} else if !snap.Stale {
				m.shown = append(m.shown, snap.Value)
			}
		}
		step := m.steps[0]
		if len(m.steps) > 1 {
			m.steps = m.steps[1:]
		}
		return answer{m.reads, step()}, nil
	})
	must(t, err)
	get(t, m.h)
	return m
}

// round makes a read necessary and returns what is shown once all is quiet and
// how many reads that took.
func (m *measured) round(steps ...func() bool) (Snapshot[answer], int) {
	m.t.Helper()
	before := m.reads
	m.shown, m.steps = nil, steps
	m.edit()
	return m.poll(before)
}

func (m *measured) poll(before int) (Snapshot[answer], int) {
	m.t.Helper()
	m.h.Hint()
	settled(m.t, m.s, 0)
	return get(m.t, m.h), m.reads - before
}

// Git finds no commit in a repository that it may not open, and Core then says
// that there is none. If anybody wrote to the repository in the same moment,
// nothing shows afterwards that this was wrong. Such an answer never shows. It
// is asked for again without waiting for another change.
func TestMissingBaselineBesideAWrite(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked %v", linked), func(t *testing.T) {
			t.Parallel()
			m := measure(t, linked, time.Hour)
			git(t, m.root, "pack-refs", "--all")
			git(t, m.root, "commit", "-q", "--allow-empty", "-m", "loose")
			for _, path := range []string{m.shared, m.record, m.obj, filepath.Dir(m.obj), filepath.Join(m.shared, "objects"), filepath.Join(m.shared, "objects/pack"), filepath.Join(m.shared, "refs"),
				filepath.Join(m.shared, "refs/heads"), filepath.Join(m.shared, m.ref), filepath.Join(m.shared, "packed-refs"), filepath.Join(m.record, "HEAD"), filepath.Join(m.shared, "config"), m.marker, filepath.Dir(m.shared), m.parent} {
				name := strings.TrimPrefix(path, filepath.Dir(m.parent))
				snap, count := m.round(func() bool { m.spoil(path); return true }, func() bool { return false })
				if snap.Value != (answer{m.reads, false}) || snap.Stale || count != 2 {
					t.Errorf("%s: %+v, stale %v, after %d reads", name, snap.Value, snap.Stale, count)
				}
				// The same write beside an answer that lacks nothing. A file can
				// have been out of reach before it was replaced, so that read
				// does not count either. A directory of the repository changes
				// with every index refresh, and no such answer comes from it.
				want := 1
				info, err := os.Lstat(path)
				must(t, err)
				if !info.IsDir() && path != m.obj || path == m.root {
					want = 2
				}
				if snap, count = m.round(func() bool { m.touch(path); return false }, func() bool { return false }); snap.Stale || snap.Value.missing || count != want {
					t.Errorf("%s: only written, %+v, stale %v, after %d reads", name, snap.Value, snap.Stale, count)
				}
			}
			if slices.ContainsFunc(m.shown, func(a answer) bool { return a.missing }) {
				t.Errorf("showed %+v", m.shown)
			}
			// A pack grows for minutes during a large fetch. Only an answer
			// that lacks the commit has to do with it.
			pack := filepath.Join(m.shared, "objects/pack/tmp_pack_test")
			m.write(pack, "")
			grow := func(missing bool) func() bool {
				return func() bool { m.write(pack, strings.Repeat("x", m.reads)); return missing }
			}
			for missing, want := range map[bool]int{false: 1, true: 2} {
				if snap, count := m.round(grow(missing), grow(false)); snap.Stale || snap.Value.missing || count != want {
					t.Errorf("a growing pack beside an answer, missing %v, gave %+v, stale %v, after %d reads", missing, snap.Value, snap.Stale, count)
				}
			}

			// There is none. That is an answer like any other. Tests that run at
			// the same time can cause one more read, see below.
			if snap, count := m.round(func() bool { return true }); snap.Value != (answer{m.reads, true}) || snap.Stale || count > 2 {
				t.Errorf("a repository without the commit gave %+v, stale %v, after %d reads", snap.Value, snap.Stale, count)
			}
			// A home directory changes all the time. One more read is enough.
			above := filepath.Dir(m.parent)
			busy := func() bool { m.touch(above); return true }
			if snap, count := m.round(busy); snap.Value != (answer{m.reads, true}) || snap.Stale || count != 2 {
				t.Errorf("work above the checkout gave %+v, stale %v, after %d reads", snap.Value, snap.Stale, count)
			}
		})
	}
}

// A repository can be busy for a long time, for example during a large fetch.
// Core must not be asked all that time, and the answer comes once it is over.
func TestMissingBaselineInABusyRepository(t *testing.T) {
	m := measure(t, false, time.Hour)
	first := get(t, m.h)
	busy := func() bool { m.touch(filepath.Join(m.shared, "objects")); return true }
	snap, count := m.round(busy)
	if snap.Value != first.Value || !snap.Stale || snap.CheckedAt != first.CheckedAt || count != 1+hasty {
		t.Fatalf("got %+v, stale %v, after %d reads", snap.Value, snap.Stale, count)
	}
	// Notices of the system arrive many times a second.
	for range 20 {
		if snap, count = m.poll(m.reads); count != 0 || !snap.Stale {
			t.Fatalf("a hint caused %d reads", count)
		}
	}
	// An edit is another question. It gets one attempt, not three.
	if snap, count = m.round(busy); count != 1 || !snap.Stale || snap.Value != first.Value {
		t.Fatalf("an edit gave %+v, stale %v, after %d reads", snap.Value, snap.Stale, count)
	}
	if snap, count = m.round(func() bool { return true }); count != 1 || snap.Stale || snap.Value != (answer{m.reads, true}) {
		t.Fatalf("a quiet repository gave %+v, stale %v, after %d reads", snap.Value, snap.Stale, count)
	}
	if snap, count = m.round(busy); count != 1+hasty || !snap.Stale {
		t.Fatalf("the next time gave %+v, stale %v, after %d reads", snap.Value, snap.Stale, count)
	}

	// After one edit and hint, only the regular pass can retry. A slow
	// check can span an entire interval, so watch the published answer
	// without requiring the periodic queue to become idle.
	const interval = 200 * time.Millisecond
	const busyReads = 2 + hasty
	steps := slices.Repeat([]func(*watched) bool{func(w *watched) bool {
		w.touch(filepath.Join(w.shared, "objects"))
		return true
	}}, busyReads)
	periodic := measure(t, false, interval, append(steps, func(*watched) bool { return true })...)
	begin := time.Now()
	periodic.edit()
	periodic.h.Hint()
	for end := begin.Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		snap = get(t, periodic.h)
		if !snap.Stale && snap.Value.missing {
			if snap.Value.read != 1+busyReads+1 {
				t.Fatalf("published %+v, want the first quiet read", snap.Value)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatalf("still %+v, stale %v", snap.Value, snap.Stale)
		}
	}
	if took := time.Since(begin); took < interval {
		t.Errorf("asked again after %v", took)
	}
}

// Nothing tells that the commit is there now but the repository itself. It can
// arrive with a fetch, or come back together with some other object.
func TestBaselineArrives(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked %v", linked), func(t *testing.T) {
			t.Parallel()
			m := measure(t, linked, time.Hour)
			missing, there := func() bool { return true }, func() bool { return false }
			dir, pack := filepath.Dir(m.obj), filepath.Join(m.shared, "objects/pack")
			for name, act := range map[string]func(){
				"a pack":                       func() { m.write(filepath.Join(pack, fmt.Sprint("pack-", m.reads, ".pack")), "") },
				"an object":                    func() { m.write(filepath.Join(dir, fmt.Sprint(m.reads)), "") },
				"an object of another kind":    func() { must(t, os.MkdirAll(filepath.Join(m.shared, "objects/zz"), 0700)) },
				"access beside another object": func() { m.spoil(dir) },
			} {
				if snap, _ := m.round(missing); snap.Stale || !snap.Value.missing {
					t.Fatalf("%s: before it %+v, stale %v", name, snap.Value, snap.Stale)
				}
				m.steps = []func() bool{there}
				if snap, count := m.poll(m.reads); count != 0 || !snap.Value.missing {
					t.Errorf("%s: read %d times without a reason", name, count)
				}
				act()
				if snap, count := m.poll(m.reads); count != 1 || snap.Stale || snap.Value.missing {
					t.Errorf("%s: after it %+v, stale %v, %d reads", name, snap.Value, snap.Stale, count)
				}
				// An answer that lacks nothing does not change with them.
				if act(); name != "an object of another kind" {
					if snap, count := m.poll(m.reads); count != 0 || snap.Stale {
						t.Errorf("%s: %d reads for nothing", name, count)
					}
				}
			}
		})
	}
}

// Why a reading is not renewed is told in fixed words, even if two reasons meet.
func TestDoubtIsNamed(t *testing.T) {
	m := measure(t, false, time.Hour)
	var told []string
	m.s.cfg.Notice = func(_, reason string) { told = append(told, reason) }
	m.round(func() bool { m.touch(m.shared); m.h.failing = time.Now().Add(-noticeDelay); return true })
	m.round(func() bool { return true })
	if !slices.Equal(told, []string{errDoubt.Error(), ""}) {
		t.Errorf("told %q", told)
	}
	for _, err := range []error{errDoubt, fmt.Errorf("%w, %w", errMoved, errDoubt)} {
		if voids(err) || errors.Is(err, store.ErrScope) || errors.Is(err, pyramid.ErrRecovery) {
			t.Errorf("%v takes the reading away", err)
		}
	}
}
