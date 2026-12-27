// Package refresh schedules bounded reads of explicitly authorized local sources.
package refresh

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/store"
)

var ErrUnavailable = errors.New("no successful source read yet")

type Config struct {
	Workers  int
	Interval time.Duration // reconciliation interval even with working OS hints
	Timeout  time.Duration // deadline for a probe, read and consistency check
	PollOnly bool
}

// Snapshot is shared by all readers. Treat Value and everything reachable
// through it as immutable. Changed closes on the next publication or retirement.
type Snapshot[T any] struct {
	Value      T
	Cursor     string
	CheckedAt  time.Time // last successful read
	Stale      bool
	StaleSince time.Time
	Changed    <-chan struct{}
}

type Stats struct {
	Bindings, Running, Queued, PeakRunning, PeakQueued int
}

type Scheduler[T any] struct {
	cfg Config
	wg  sync.WaitGroup

	mu     sync.Mutex // queue and publication state only, never source I/O
	ready  *sync.Cond
	queue  []*Binding[T]
	active map[string]*Binding[T]
	stats  Stats
}

type Binding[T any] struct {
	s      *Scheduler[T]
	reg    *store.Registration
	inputs Inputs
	read   func(context.Context, Changes, *T) (T, error)
	commit func(context.Context, *T) error
	ctx    context.Context
	cancel context.CancelFunc

	// Guarded by s.mu. At most one queue entry or one running worker,
	// plus a single bit requesting a follow-up after an in-flight read.
	queued, running, pending bool
	current                  Snapshot[T]
	changed                  chan struct{}

	// A single worker owns the source revision, the listener owns OS handles.
	revision revision
	targets  chan watchRequest
}

// New creates one worker pool for the service owner. Close it on shutdown.
func New[T any](cfg Config) (*Scheduler[T], error) {
	if cfg.Workers < 0 || cfg.Workers > 64 || cfg.Interval < 0 || cfg.Timeout < 0 {
		return nil, errors.New("invalid refresh limits")
	}
	if cfg.Workers == 0 {
		cfg.Workers = 3
	}
	if cfg.Interval == 0 {
		cfg.Interval = 5 * time.Second
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}
	s := &Scheduler[T]{cfg: cfg, active: make(map[string]*Binding[T])}
	s.ready = sync.NewCond(&s.mu)
	for range cfg.Workers {
		s.wg.Go(s.worker)
	}
	return s, nil
}

// Add starts reconciliation immediately. read must honor cancellation and
// return an immutable candidate, without publishing it. previous is nil until
// a consistent read succeeds. A meter-only change can reuse previous data.
func (s *Scheduler[T]) Add(reg *store.Registration, in Inputs, read func(context.Context, Changes, *T) (T, error)) (*Binding[T], error) {
	return s.AddWithCommit(reg, in, read, nil)
}

// AddWithCommit invokes commit after validating the candidate against the
// source and registration, before sharing it. Keep commits scoped, cancellable
// and idempotent. A failed commit leaves the last success stale for retry.
func (s *Scheduler[T]) AddWithCommit(reg *store.Registration, in Inputs, read func(context.Context, Changes, *T) (T, error), commit func(context.Context, *T) error) (*Binding[T], error) {
	if reg == nil || read == nil || !in.valid(reg.Root()) {
		return nil, store.ErrScope
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil || s.active[reg.ID()] != nil {
		return nil, store.ErrScope
	}
	select {
	case <-reg.Done():
		return nil, store.ErrScope
	default:
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &Binding[T]{s: s, reg: reg, inputs: in, read: read, commit: commit, ctx: ctx, cancel: cancel,
		changed: make(chan struct{}), targets: make(chan watchRequest)}
	s.active[reg.ID()] = h
	s.wg.Go(h.listen)
	h.enqueue()
	return h, nil
}

func (s *Scheduler[T]) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.Bindings, st.Queued = len(s.active), len(s.queue)
	return st
}

// Hint requests a source check. A hint alone cannot invalidate a successful
// computation or force another native read.
func (h *Binding[T]) Hint() {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	h.enqueue()
}

func (h *Binding[T]) enqueue() {
	if h.ctx.Err() != nil || h.queued {
		return
	}
	if h.running {
		h.pending = true
		return
	}
	s := h.s
	h.queued = true
	s.queue = append(s.queue, h)
	s.stats.PeakQueued = max(s.stats.PeakQueued, len(s.queue))
	s.ready.Signal()
}

func (s *Scheduler[T]) worker() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.active != nil {
		if len(s.queue) == 0 {
			s.ready.Wait()
			continue
		}
		h := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		h.queued, h.running = false, true
		s.stats.Running++
		s.stats.PeakRunning = max(s.stats.PeakRunning, s.stats.Running)
		last := h.current
		s.mu.Unlock()

		result, err := h.poll(last)

		s.mu.Lock()
		s.stats.Running--
		h.running = false
		if h.ctx.Err() != nil {
			delete(s.active, h.reg.ID())
			continue
		}
		select {
		case <-h.reg.Done():
			h.stop()
			continue
		default:
		}
		h.publish(result, err)
		// A busy binding rejoins at the tail, after all waiting projects.
		if h.pending || errors.Is(err, errMoved) {
			h.pending = false
			h.enqueue()
		}
	}
}

var errMoved = errors.New("source changed during refresh")

// The plan can rotate in place without changing the registered directory.
// Remove the previous plan as soon as its replacement is observed, even if
// the next read is slow or fails. Only the binding's worker sees revision.
func (h *Binding[T]) withdrawPriorPlan(seen revision) bool {
	if seen.Workspace == "" || h.revision.Workspace == "" || seen.Workspace == h.revision.Workspace {
		return false
	}
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if h.ctx.Err() == nil && !h.current.CheckedAt.IsZero() {
		h.current = Snapshot[T]{}
		close(h.changed)
		h.changed = make(chan struct{})
	}
	return true
}

func (h *Binding[T]) poll(last Snapshot[T]) (*T, error) {
	ctx, cancel := context.WithTimeout(h.ctx, h.s.cfg.Timeout)
	defer cancel()
	before, targets, err := h.probe(ctx)
	if h.withdrawPriorPlan(before) {
		last = Snapshot[T]{}
	}
	if err != nil {
		return nil, err
	}
	if !h.s.cfg.PollOnly {
		update := watchRequest{targets, make(chan struct{})}
		select {
		case h.targets <- update:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-update.ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	first := last.CheckedAt.IsZero()
	changed := before.changes(h.revision, first, h.inputs)
	var prev *T
	if !first {
		prev = &last.Value
		if !changed.Pyramid() && !changed.Meter && !changed.History {
			if !last.Stale {
				return nil, nil
			}
			// An interrupted probe can leave us stale even with matching stamps.
			changed.Source = true
			changed.Meter = h.inputs.MeterDir != ""
			changed.History = h.inputs.ProbeHistory != nil
		}
	}
	value, err := h.read(ctx, changed, prev)
	if err != nil {
		return nil, err
	}
	after, _, err := h.probe(ctx)
	h.withdrawPriorPlan(after)
	if err != nil {
		return nil, err
	}
	if before != after {
		return nil, errMoved
	}
	if err := h.reg.Check(ctx); err != nil {
		return nil, err
	}
	if h.commit != nil {
		if err := h.commit(ctx, &value); err != nil {
			return nil, err
		}
		if err := h.reg.Check(ctx); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.revision = after
	return &value, nil
}

func (h *Binding[T]) publish(value *T, err error) {
	now := time.Now().UTC()
	if err != nil {
		if h.current.Stale {
			return
		}
		h.current.Stale, h.current.StaleSince = true, now
	} else if value != nil {
		h.current = Snapshot[T]{Value: *value, CheckedAt: now}
	} else {
		return // unchanged
	}
	var token [16]byte
	rand.Read(token[:])
	h.current.Cursor = hex.EncodeToString(token[:])
	close(h.changed)
	h.changed = make(chan struct{})
	h.current.Changed = h.changed
}

// Snapshot waits for the first attempt. Cancelling this wait leaves the shared
// read and other clients alone. Compare Cursor and use Changed from this same
// value to subscribe without a gap or a per-client queue.
func (h *Binding[T]) Snapshot(ctx context.Context) (Snapshot[T], error) {
	var empty Snapshot[T]
	h.s.mu.Lock()
	wait, ready := h.changed, h.current.Cursor != ""
	h.s.mu.Unlock()
	if !ready {
		select {
		case <-ctx.Done():
			return empty, ctx.Err()
		case <-wait:
		}
	}
	if h.ctx.Err() != nil {
		return empty, store.ErrScope
	}
	if err := h.reg.Check(ctx); err != nil {
		return empty, err
	}
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if h.ctx.Err() != nil {
		return empty, store.ErrScope
	}
	if h.current.CheckedAt.IsZero() {
		return empty, ErrUnavailable
	}
	return h.current, nil
}

// Close cancels just this registration and retires all its publications.
func (h *Binding[T]) Close() {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	h.stop()
}

func (h *Binding[T]) stop() {
	if h.ctx.Err() != nil {
		return
	}
	h.cancel()
	close(h.changed)
	h.current = Snapshot[T]{}
	s := h.s
	// Keep the registration reserved until its worker leaves the adapter.
	if !h.running {
		delete(s.active, h.reg.ID())
	}
	if h.queued {
		i := slices.Index(s.queue, h)
		s.queue = slices.Delete(s.queue, i, i+1)
	}
}

// Close retires all bindings and joins workers and OS listeners.
func (s *Scheduler[T]) Close() {
	s.mu.Lock()
	for _, h := range s.active {
		h.stop()
	}
	s.active = nil
	s.ready.Broadcast()
	s.mu.Unlock()
	s.wg.Wait()
}
