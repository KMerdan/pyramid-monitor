// Package refresh schedules bounded reads of explicitly authorized local sources.
package refresh

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"golang.org/x/sys/unix"
)

var ErrUnavailable = errors.New("no successful source read yet")

type Config struct {
	Workers  int
	Interval time.Duration // reconciliation interval even with working OS hints
	Timeout  time.Duration // deadline for a probe, read and consistency check
	PollOnly bool
	// Notice receives a grant ID and fixed text when the lasting reason for
	// its failed reads changes, and no text once they succeed again. It runs
	// on a worker and must return promptly.
	Notice func(grant, reason string)
}

// Snapshot is shared by all readers. Treat Value and everything reachable
// through it as immutable. Changed closes on the next publication or retirement.
type Snapshot[T any] struct {
	Value      T
	Cursor     string
	CheckedAt  time.Time // last successful read
	Stale      bool
	StaleSince time.Time
	// Recovery is set only while the source itself says that a change was cut
	// short. A busy, locked or denied source needs no repair and never sets it.
	Recovery bool
	Changed  <-chan struct{}

	denials uint64 // of the registration, before anything was read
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
	timerOnly                bool // the queued check can start with the smaller inputs
	current                  Snapshot[T]
	changed                  chan struct{}

	// A single worker owns the source revision, the denials known at the start
	// of its read and the reported failure. The listener owns OS handles.
	revision    revision
	dirs        []directory
	sourceAfter time.Time // earliest unprompted full sweep of a large checkout
	places      notes     // at the last probe
	closed      []string  // objects that the last accepted read could not open
	doubt       doubt
	denials     uint64
	failing     time.Time
	noticed     string
	targets     chan watchRequest
}

// doubt counts the answers in a row that were kept back although nobody can
// tell whether anything was wrong with them, and names what the last of them
// had read.
type doubt struct {
	count    int
	revision revision
	at       time.Time
	err      error
}

// hasty is how many of them are asked for again at once.
const hasty = 2

// hold keeps an answer back. The reasons share one count, so that the project
// cannot keep Core busy by giving a new one each time.
func (h *Binding[T]) hold(read revision, err error) error {
	h.doubt = doubt{h.doubt.count + 1, read, time.Now(), err}
	if h.doubt.count > hasty {
		return err
	}
	return fmt.Errorf("%w, %w", errMoved, err)
}

// held returns the reason not to ask Core again yet. There is nothing new to
// read, or the project changes so much that Core cannot read it.
func (h *Binding[T]) held(now revision) error {
	d := h.doubt
	if d.count > hasty && time.Since(d.at) < h.s.cfg.Interval/2 && (d.revision == now || d.err == pyramid.ErrUnsure) {
		return d.err
	}
	return nil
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

// A timer tick needs no follow-up while a check is already under way.
// A real hint, even if it arrives after the tick, always asks for all sources.
func (h *Binding[T]) tick() {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if !h.running && !h.queued {
		h.enqueue()
		h.timerOnly = true
	}
}

func (h *Binding[T]) enqueue() {
	h.timerOnly = false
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
		h.denials = h.reg.Denials() // first, so that a later one voids this read
		h.dropVoid()
		last, timerOnly := h.current, h.timerOnly
		s.mu.Unlock()

		result, err := h.poll(last, timerOnly)
		if errors.Is(err, pyramid.ErrAccess) {
			err = store.ErrAccess
		}
		h.notice(err)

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

var (
	errMoved = errors.New("source changed during refresh")
	// Access was denied while the read ran, even if only for a moment. Its
	// replies may be from before that.
	errLate = fmt.Errorf("%w, %w", errMoved, store.ErrAccess)
	// Core did not find a commit, and that need not be true.
	errDoubt = errors.New("coverage baseline not confirmed")
)

// withdraw takes the last reading back from every client. Call it with s.mu.
func (h *Binding[T]) withdraw() {
	if h.ctx.Err() == nil && !h.current.CheckedAt.IsZero() {
		h.current = Snapshot[T]{}
		close(h.changed)
		h.changed = make(chan struct{})
	}
}

// dropVoid withdraws a reading from before the latest denial, whoever met it
// and however short it was. Call it with s.mu.
func (h *Binding[T]) dropVoid() bool {
	void := !h.current.CheckedAt.IsZero() && h.current.denials != h.reg.Denials()
	if void {
		h.withdraw()
	}
	return void
}

// The plan can rotate in place without changing the registered directory.
// Remove the previous plan as soon as its replacement is observed, even if
// the next read is slow or fails. Only the binding's worker sees revision.
func (h *Binding[T]) withdrawPriorPlan(seen revision) bool {
	if seen.Workspace == "" || h.revision.Workspace == "" || seen.Workspace == h.revision.Workspace {
		return false
	}
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	h.withdraw()
	return true
}

// The default deadline includes two source sweeps. A background macOS
// job can take most of the ordinary budget on one large sweep alone.
// Keep the longer deadline fixed at the start, and lift the shorter one
// only when the source inventory actually crosses the threshold.
func attemptContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc, *time.Timer) {
	if timeout != 0 {
		ctx, cancel := context.WithTimeout(parent, timeout)
		return ctx, cancel, nil
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	ordinary := time.AfterFunc(30*time.Second, cancel)
	return ctx, func() { ordinary.Stop(); cancel() }, ordinary
}

func (h *Binding[T]) poll(last Snapshot[T], timerOnly bool) (*T, error) {
	ctx, cancel, ordinary := attemptContext(h.ctx, h.s.cfg.Timeout)
	defer cancel()
	value, err := h.collect(ctx, last, timerOnly, ordinary)
	if ctx.Err() == context.Canceled && h.ctx.Err() == nil && errors.Is(err, context.Canceled) {
		return nil, context.DeadlineExceeded // ordinary timer expired
	}
	return value, err
}

func (h *Binding[T]) collect(ctx context.Context, last Snapshot[T], timerOnly bool, ordinary *time.Timer) (*T, error) {
	// Between large source sweeps still reconcile the plan, checkpoints,
	// Git, runtime and optional inputs. A short check can only skip work.
	// Never read or publish from it, even on a meter-only change.
	if timerOnly && !last.CheckedAt.IsZero() && !last.Stale && time.Now().Before(h.sourceAfter) {
		now, seen, err := h.probe(ctx, false, nil)
		if h.withdrawPriorPlan(now) {
			last = Snapshot[T]{}
		}
		if err != nil {
			return nil, err
		}
		now.source = h.revision.source
		if now == h.revision && !h.gitChanged(seen.places, now, &last.Value) {
			if same, err := unchangedDirs(ctx, h.dirs); err != nil || same {
				return nil, err
			}
		}
	}
	before, seen, err := h.probe(ctx, true, ordinary)
	if h.withdrawPriorPlan(before) {
		last = Snapshot[T]{}
	}
	if err != nil {
		return nil, err
	}
	if !h.s.cfg.PollOnly {
		update := watchRequest{seen.targets, make(chan struct{})}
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
	if err := h.held(before); err != nil {
		return nil, err
	}
	first := last.CheckedAt.IsZero()
	changed := before.changes(h.revision, first, h.inputs)
	objects := filepath.Join(before.Repository(), "objects")
	changed.Git = changed.Git || h.gitChanged(seen.places, before, &last.Value)
	h.places = seen.places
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
	single, opened := notes{}, notes{}
	if changed.Pyramid() {
		single.look(before.Objects()...)
	}
	value, err := h.read(ctx, changed, prev)
	if voids(err) {
		h.reg.Deny() // at once, since another look takes its time
	}
	// Look again whatever came out. Another plan may have taken the place
	// meanwhile, and the earlier one must go now, not with the next poll. A
	// failure, and even an answer, can also stem from a denial that is over.
	after, again, late := h.probe(ctx, true, nil)
	h.withdrawPriorPlan(after)
	switch {
	case voids(late):
		return nil, late
	case late != nil: // so the probe stopped somewhere on its way
		again.places, again.trees, opened = seen.places.again(), seen.trees.again(), single.again()
	case changed.Pyramid():
		opened.look(after.Objects()...)
	}
	unsure := errors.Is(err, pyramid.ErrUnsure)
	if h.lost(before, seen, again) || single.touched(opened, nil) || voids(err) && !unsure && late == nil && before != after {
		return nil, errLate
	}
	if unsure {
		return nil, h.hold(before, pyramid.ErrUnsure)
	}
	if err = cmp.Or(err, late); err != nil {
		return nil, err
	}
	// A file of the repository that was written meanwhile can hide a denial,
	// just as one of the project. Packs grow as long as a fetch runs, and only
	// an answer that lacks a commit can come from those. See below.
	if before != after || seen.activity.touched(again.activity, nil) || changed.Pyramid() && seen.places.rewritten(again.places, objects) {
		return nil, errMoved
	}
	// What was written to the repository meanwhile can hide that Git was kept
	// out of it, or was the reason itself. That goes for the directories above
	// it as well, but a home directory never comes to rest. Ask once for those.
	git := before.Repository()
	if changed.Pyramid() && lacks(&value) && (!maps.Equal(seen.places.within(git), again.places.within(git)) || !maps.Equal(single, opened) ||
		h.doubt.count == 0 && !maps.Equal(seen.places, again.places)) {
		return nil, h.hold(before, errDoubt)
	}
	if err := h.accept(ctx); err != nil {
		return nil, err
	}
	if h.commit != nil {
		if err := h.commit(ctx, &value); err != nil {
			return nil, err
		}
		if err := h.accept(ctx); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.revision, h.places, h.doubt = after, again.places, doubt{}
	if changed.Pyramid() {
		h.closed = slices.DeleteFunc(slices.Collect(maps.Keys(opened)), func(path string) bool { return !denied(path) })
	}
	return &value, nil
}

// The last answer can lack what Git could not open or find then. Nothing
// else tells that it is there now.
func (h *Binding[T]) gitChanged(places notes, now revision, last *T) bool {
	objects := filepath.Join(now.Repository(), "objects")
	return h.places.touched(places, nil) || slices.ContainsFunc(h.closed, func(path string) bool { return !denied(path) }) ||
		lacks(last) && !maps.Equal(h.places.within(objects), places.within(objects))
}

// lacks tells that Core missed a commit that this answer needed. Core cannot
// tell whether the repository has none or was only out of reach.
func lacks[T any](answer *T) bool {
	v, ok := any(answer).(interface{ LacksBaseline() bool })
	return ok && answer != nil && v.LacksBaseline()
}

func denied(path string) bool { return errors.Is(unix.Access(path, unix.R_OK), os.ErrPermission) }

// voids tells a denied or unverified project from every other failure.
// Nothing read before can be confirmed then.
func voids(err error) bool {
	return errors.Is(err, store.ErrAccess) || errors.Is(err, store.ErrUnsure) || errors.Is(err, pyramid.ErrAccess) || errors.Is(err, pyramid.ErrUnsure)
}

// accept checks the grant again and that nobody was denied during this read.
func (h *Binding[T]) accept(ctx context.Context) error {
	if err := h.reg.Check(ctx); err != nil {
		return err
	}
	if h.denials != h.reg.Denials() {
		return errLate
	}
	return nil
}

func (h *Binding[T]) publish(value *T, err error) {
	now := time.Now().UTC()
	if voids(err) {
		h.reg.Deny() // also voids the replies that are on their way
	}
	if err != nil {
		h.dropVoid() // instead of showing it as stale
		recovery := errors.Is(err, pyramid.ErrRecovery)
		if h.current.Stale && h.current.Recovery == recovery {
			return
		}
		if !h.current.Stale {
			h.current.Stale, h.current.StaleSince = true, now
		}
		h.current.Recovery = recovery
	} else if value != nil {
		h.current = Snapshot[T]{Value: *value, CheckedAt: now, denials: h.denials}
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

// A read that meets a commit can fail in several ways and succeeds on the next
// attempt. Mention such a reason only when it lasts.
const noticeDelay = 30 * time.Second

func (h *Binding[T]) notice(err error) {
	if h.s.cfg.Notice == nil || h.ctx.Err() != nil {
		return
	}
	reason := ""
	if err == nil {
		h.failing = time.Time{}
	} else {
		if h.failing.IsZero() {
			h.failing = time.Now()
		}
		definite := errors.Is(err, pyramid.ErrRecovery) || errors.Is(err, pyramid.ErrUnlocked) || errors.Is(err, pyramid.ErrRuntime)
		if !definite && time.Since(h.failing) < noticeDelay {
			return
		}
		// Never forward the text of an arbitrary error. It can name a path.
		reason = pyramid.Diagnosis(err)
		if reason == "" {
			reason = "local source cannot be read"
		}
		for _, known := range []error{errMoved, errDoubt, pyramid.ErrUnsure, store.ErrScope, store.ErrAccess, store.ErrUnsure, context.DeadlineExceeded} {
			if errors.Is(err, known) {
				reason = known.Error()
			}
		}
	}
	if reason != h.noticed {
		h.noticed = reason
		h.s.cfg.Notice(h.reg.ID(), reason)
	}
}

// Snapshot waits for the first attempt. Cancelling this wait leaves the shared
// read and other clients alone. Compare Cursor and use Changed from this same
// value to subscribe without a gap or a per-client queue.
func (h *Binding[T]) Snapshot(ctx context.Context) (Snapshot[T], error) {
	var empty Snapshot[T]
	h.s.mu.Lock()
	h.renew()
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
	if err := h.reg.Readable(ctx); err != nil {
		return empty, err
	}
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if h.ctx.Err() != nil {
		return empty, store.ErrScope
	}
	h.renew()
	if h.current.CheckedAt.IsZero() {
		return empty, ErrUnavailable
	}
	return h.current, nil
}

// Withdrawn tells that the last reading was taken back and that Snapshot now
// waits for another one.
func (h *Binding[T]) Withdrawn() bool {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.current.Cursor == ""
}

// renew orders a new reading in place of a void one. Call it with s.mu.
func (h *Binding[T]) renew() {
	if h.dropVoid() {
		h.enqueue()
	}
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
