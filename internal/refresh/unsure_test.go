package refresh

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
)

// doubtful holds a binding. As many reads as are left fail over something that
// changes while Core cannot read it.
type doubtful struct {
	*watched
	s    *Scheduler[int]
	h    *Binding[int]
	left atomic.Int64
	mu   sync.Mutex
	at   []time.Time // of each read
}

func (d *doubtful) reads() []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.at)
}

func suspect(t *testing.T, interval time.Duration) *doubtful {
	t.Helper()
	d := &doubtful{watched: watch54(t, false), s: pool[int](t, Config{Interval: interval, PollOnly: true})}
	var err error
	d.h, err = d.s.Add(d.reg, d.in, func(context.Context, Changes, *int) (int, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.at = append(d.at, time.Now())
		if d.left.Add(-1) < 0 {
			return len(d.at), nil
		}
		d.touch(filepath.Join(d.meta, "plan.json"))
		return 0, pyramid.ErrUnsure
	})
	must(t, err)
	get(t, d.h)
	return d
}

// A program can write to a project all the time without the lock. As long as
// Core cannot read it, no earlier reading counts, and Core is not asked over
// and over again, whatever changes. The regular pass reads it once that is
// over. Nobody has to write anything for that.
func TestUnsureProjectIsLeftAlone(t *testing.T) {
	d := suspect(t, time.Hour)
	gone := func(what string, want int) {
		t.Helper()
		before := len(d.reads())
		d.h.Hint()
		settled(t, d.s, 0)
		if snap, err := d.h.Snapshot(t.Context()); !errors.Is(err, ErrUnavailable) || len(d.reads())-before != want {
			t.Fatalf("%s gave %+v, %v, after %d reads", what, snap, err, len(d.reads())-before)
		}
	}
	d.left.Store(1000)
	d.edit()
	gone("the first failure", 1+hasty)
	for i := range 20 {
		if i%2 == 0 {
			d.edit()
			d.touch(filepath.Join(d.meta, "plan.json"))
		}
		gone("a hint", 0)
	}
	d.left.Store(0)
	gone("a hint after the last write", 0)
	must(t, d.reg.Check(t.Context()))

	for _, interval := range []time.Duration{200 * time.Millisecond, time.Second} {
		d := suspect(t, interval)
		first := len(d.reads())
		d.left.Store(1 + hasty)
		d.edit()
		d.h.Hint()
		var snap Snapshot[int]
		for end := time.Now().Add(20 * time.Second); snap.Value != first+2+hasty; time.Sleep(time.Millisecond) {
			snap, _ = d.h.Snapshot(t.Context())
			if time.Now().After(end) {
				t.Fatalf("no reading after %d reads", len(d.reads())-first)
			}
		}
		if all := d.reads()[first:]; snap.Stale || len(all) != 2+hasty || all[1+hasty].Sub(all[hasty]) < interval/2 {
			t.Errorf("came back as %+v, read at %v with an interval of %v", snap, all, interval)
		}
	}
}

// The bound holds for all reasons together, and a success ends it.
func TestOneBoundForAllDoubts(t *testing.T) {
	w := watch54(t, false)
	s := pool[answer](t, Config{Interval: time.Hour, PollOnly: true})
	reads := 0
	unsure := false
	h, err := s.Add(w.reg, w.in, func(context.Context, Changes, *answer) (answer, error) {
		reads++
		if w.edits == 0 || w.edits == 2 {
			return answer{reads, false}, nil
		}
		if unsure = !unsure; unsure {
			w.touch(filepath.Join(w.meta, "plan.json"))
			return answer{}, pyramid.ErrUnsure
		}
		w.touch(filepath.Join(w.shared, "objects"))
		return answer{reads, true}, nil
	})
	must(t, err)
	get(t, h)
	for i, want := range []int{1 + hasty, 1, 1 + hasty} {
		before := reads
		if w.edit(); w.edits == 2 {
			h.doubt.at = time.Time{} // half an interval ago
		}
		h.Hint()
		settled(t, s, 0)
		if reads-before != want {
			t.Errorf("round %d took %d reads", i, reads-before)
		}
	}
}

// The log says what happened, not what may have been the reason.
func TestUnsureIsNamed(t *testing.T) {
	d := suspect(t, time.Hour)
	var told []string
	d.s.cfg.Notice = func(_, reason string) { told = append(told, reason) }
	d.h.failing = time.Now().Add(-noticeDelay)
	d.left.Store(1 + hasty)
	d.edit()
	d.h.Hint()
	settled(t, d.s, 0)
	d.h.doubt.at = time.Time{} // half an interval ago
	d.h.Hint()
	settled(t, d.s, 0)
	if !slices.Equal(told, []string{pyramid.ErrUnsure.Error(), ""}) {
		t.Errorf("told %q", told)
	}
	if text := strings.ToLower(told[0]); strings.Contains(text, "permission") || strings.Contains(text, "denied") || strings.Contains(text, "access") {
		t.Errorf("claims a reason: %q", text)
	}
	for _, err := range []error{pyramid.ErrUnsure, fmt.Errorf("%w, %w", errMoved, pyramid.ErrUnsure)} {
		if !voids(err) || errors.Is(err, pyramid.ErrAccess) || errors.Is(err, pyramid.ErrRecovery) {
			t.Errorf("%v does not take the reading away, or for another reason", err)
		}
	}
}
