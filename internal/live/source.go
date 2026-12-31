// Package live composes the opt-in native observer, counters, projections,
// scheduler and authorized v1 service. Collectors never accept client paths.
package live

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	"github.com/KMerdan/pyramid-monitor/adapter/history"
	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	ledger "github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/internal/ingest"
	"github.com/KMerdan/pyramid-monitor/internal/quality"
	"github.com/KMerdan/pyramid-monitor/internal/refresh"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/internal/usage"
	"github.com/KMerdan/pyramid-monitor/protocol/insights"
	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

type Options struct {
	History                                 []history.Source
	Runtime, Python, CheckpointDir, Account string
	Receipts                                bool
	// Activity is Core's private usage directory. It holds counts of model
	// requests for every project, and Core returns those of one plan.
	Activity string
	// Notice explains lasting read failures. See refresh.Config.
	Notice func(grant, reason string)
}
type sample struct {
	history       *history.View
	host          []ledger.Evidence
	incomplete    bool
	insights      *insights.Details
	native        pyramid.Snapshot
	counters      []codex.Record
	issues        codex.Report
	metrics       map[string]service.Metric
	observed      time.Time
	historyCursor string
}

// LacksBaseline tells the scheduler that Core did not find the commit that the
// coverage of changed lines starts from.
func (v sample) LacksBaseline() bool {
	c := v.native.Coverage
	return c != nil && c.Reason == "baseline_unavailable"
}

type source struct {
	ctx      context.Context
	bindings map[*store.Registration]*refresh.Binding[sample]
}

func Open(parent context.Context, regs []*store.Registration, opts Options) (service.Source, func(), error) {
	return start(parent, regs, opts, refresh.Config{Notice: opts.Notice})
}
func start(parent context.Context, regs []*store.Registration, opts Options, cfg refresh.Config) (service.Source, func(), error) {
	native := opts.Runtime != ""
	if len(regs) == 0 || native != (opts.Python != "") || native != (opts.CheckpointDir != "") || !native && (opts.Receipts || opts.Activity != "" || opts.Account == "" && len(opts.History) == 0) {
		return nil, nil, errors.New("choose a complete trusted runtime or an approved local counter scope")
	}
	var catalog *history.Collector
	if len(opts.History) > 0 {
		projects := map[string]string{}
		for _, r := range regs {
			if r == nil || r.Check(parent) != nil || projects[r.Root()] != "" {
				return nil, nil, store.ErrScope
			}
			projects[r.Root()] = r.ID()
		}
		var err error
		catalog, err = history.New(opts.History, projects)
		if err != nil {
			return nil, nil, err
		}
	}
	sched, err := refresh.New[sample](cfg)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	stop := func() { cancel(); sched.Close() }
	src := &source{ctx: ctx, bindings: make(map[*store.Registration]*refresh.Binding[sample])}
	for _, reg := range regs {
		if reg == nil || native && reg.Metadata() != ".pyramid" || reg.Check(ctx) != nil {
			stop()
			return nil, nil, store.ErrScope
		}
		in := refresh.Inputs{Python: opts.Python, Runtime: opts.Runtime, CheckpointDir: opts.CheckpointDir, ActivityDir: opts.Activity, Receipts: opts.Receipts, UsageOnly: !native}
		// Probes and the read run serially on this binding. The scheduler
		// rechecks the stamp before committing an immutable publication.
		var scoped history.View
		if catalog != nil {
			go func() {
				select {
				case <-reg.Done():
					catalog.Forget(reg.ID())
				case <-ctx.Done():
				}
			}()
			in.ProbeHistory = func(ctx context.Context) ([32]byte, error) {
				view, err := catalog.Scan(ctx, reg.ID())
				scoped = view
				return view.Stamp, err
			}
		}
		meter := codex.Scope{WorktreeID: reg.ID(), Checkout: reg.Root(), AccountHome: opts.Account}
		if opts.Account != "" {
			in.MeterDir, err = meter.Location()
			if err != nil {
				stop()
				return nil, nil, err
			}
		}
		adapter := pyramid.Config{WorktreeID: reg.ID(), Root: reg.Root(), Python: opts.Python, Runtime: opts.Runtime, CheckpointDir: opts.CheckpointDir,
			ActivityDir: opts.Activity, CollectUsage: opts.Receipts, Panel: true}
		read := func(ctx context.Context, changes refresh.Changes, prev *sample) (sample, error) {
			var out sample
			if prev != nil {
				out = *prev
			}
			if native && (prev == nil || changes.Pyramid()) {
				reader, err := pyramid.Bind(ctx, adapter)
				if err != nil {
					return sample{}, err
				}
				// An edit, a checkpoint or a model request leaves the
				// published history alone. Read only what they can change.
				unchanged := prev != nil && !changes.Publication && !changes.Events && !changes.Runtime
				out.native, err = reader.Refresh(ctx, time.Now().UTC(), out.native, unchanged)
				if err != nil {
					return sample{}, err
				}
			}
			if opts.Account != "" {
				if current, err := meter.Location(); err != nil || current != in.MeterDir {
					return sample{}, store.ErrScope
				}
				if prev == nil || changes.Meter {
					var err error
					out.counters, out.issues, err = codex.Scan(ctx, meter)
					if err != nil {
						return sample{}, err
					}
				}
			}
			if catalog != nil {
				snapshot := scoped
				out.history = &snapshot
			}
			out.observed = time.Now().UTC()
			if err := out.prepare(ctx, reg.ID()); err != nil {
				return sample{}, err
			}
			// These flags describe enabled inputs, even when none of the
			// selected accounts has a matching request in this checkout.
			for _, src := range opts.History {
				out.metrics["history."+src.Kind] = known(1)
			}
			if opts.Account != "" {
				out.metrics["meter.codex"] = known(1)
			}
			if opts.Activity != "" {
				out.metrics["meter.worker"] = known(1)
			}
			if opts.Receipts {
				out.metrics["meter.receipts"] = known(1)
			}
			if out.incomplete {
				out.metrics["meter.incomplete"] = known(1)
			}
			return out, nil
		}
		commit := func(ctx context.Context, v *sample) error {
			if err := ingest.Publication(ctx, reg, v.native.Observations, v.counters); err != nil {
				return err
			}
			if err := ingest.TestReports(ctx, reg, v.native.TestReports(v.observed)); err != nil {
				return err
			}
			state, err := reg.Snapshot(ctx)
			v.historyCursor = state.Cursor
			return err
		}
		binding, err := sched.AddWithCommit(reg, in, read, commit)
		if err != nil {
			stop()
			return nil, nil, err
		}
		src.bindings[reg] = binding
	}
	return src, stop, nil
}

func (v *sample) prepare(ctx context.Context, id string) error {
	m := map[string]service.Metric{}
	detail := &insights.Details{}
	if v.native.WorktreeID != "" {
		report, err := quality.Analyze(v.native, v.observed)
		if err != nil {
			return err
		}
		describe(detail, m, v.native, report)
		for k, x := range report.Metrics {
			m[k] = service.Metric{State: x.State, Value: x.Value, Reason: x.Reason}
		}
	}
	host := make([]ledger.Evidence, 0, len(v.counters))
	for _, r := range v.counters {
		if err := ctx.Err(); err != nil {
			return err
		}
		e, err := usage.Private(id, r)
		if err != nil {
			return err
		}
		host = append(host, e)
	}
	var partial bool
	if v.history != nil {
		host, partial = v.history.Reconcile(host)
	}
	v.host = host
	v.incomplete = partial || v.issues.Invalid+v.issues.Conflicts > 0
	evidence := append(slices.Clone(v.native.Usage), host...)
	report, err := usage.Analyze(id, v.native.Context.PlanID, nil, time.Time{}, time.Time{}, v.observed, evidence...)
	if err != nil {
		return err
	}
	for k, x := range usage.ObservedMetrics(report) {
		if v.incomplete {
			x.Reason = "incomplete"
			if v.issues.Conflicts > 0 {
				x.Reason = "conflict"
			}
			if x.Value != nil {
				x.State = "partial"
			}
		}
		m[k] = service.Metric{State: x.State, Value: x.Value, Reason: x.Reason}
	}
	describeUsage(detail, report, v.incomplete)
	v.insights = detail
	v.metrics = m
	return nil
}

func (s *source) Snapshot(ctx context.Context, r *store.Registration) (service.Snapshot, error) {
	h := s.bindings[r]
	if h == nil {
		return service.Snapshot{}, store.ErrScope
	}
	snap, err := h.Snapshot(ctx)
	if err != nil {
		return service.Snapshot{}, err
	}
	out := service.Snapshot{Panel: snap.Value.native.Panel, Cursor: snap.Cursor, AsOf: snap.Value.observed, Freshness: "current", Metrics: snap.Value.metrics, Insights: snap.Value.insights}
	if !snap.Stale {
		out.Measurements = measurementDetails(snap.Value.native)
	}
	if snap.Stale {
		out.Freshness = "stale"
		out.Panel = nil
		out.Insights = nil
		out.Metrics = maps.Clone(out.Metrics)
		// These hold for the sources at that time only. A requirement, an
		// audit or a count is still a fact about the past.
		for _, key := range []string{"current_proof", "released", "linked_revision", "coverage_bp", "covered_lines", "total_lines",
			"qa_passed", "qa_failed", "qa_skipped", "evidence_bp", "proofs_current", "proofs_stale", "proofs_missing"} {
			if _, ok := out.Metrics[key]; ok {
				out.Metrics[key] = service.Metric{State: "unavailable", Reason: "incomplete"}
			}
		}
		if snap.Recovery {
			out.Extensions = map[string]bool{service.RecoveryRequired: true}
		}
	}
	return out, nil
}

// One coalesced change slot per client. The scheduler closes the previous
// publication's signal, so the snapshot and subscribing cursor cannot race.
func (s *source) Subscribe(ctx context.Context, r *store.Registration, after string) (<-chan struct{}, func(), error) {
	h := s.bindings[r]
	if h == nil {
		return nil, nil, store.ErrScope
	}
	snap, err := h.Snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	if snap.Cursor != after {
		return nil, nil, store.ErrCursor
	}
	ctx, cancel := context.WithCancel(s.ctx)
	ch := make(chan struct{}, 1)
	hint := func() {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.Done():
				return
			case <-snap.Changed:
				if h.Withdrawn() {
					hint() // now, since the next reading can take a while
				}
				next, err := h.Snapshot(ctx)
				if err != nil {
					return
				}
				snap = next
				hint()
			}
		}
	}()
	return ch, cancel, nil
}

func (s *source) Inspect(ctx context.Context, reg *store.Registration, after, selection string) (plan.Inspection, error) {
	var empty plan.Inspection
	h := s.bindings[reg]
	if h == nil {
		return empty, store.ErrScope
	}
	snap, err := h.Snapshot(ctx)
	if err != nil {
		return empty, err
	}
	if snap.Stale || snap.Cursor != after {
		return empty, store.ErrCursor
	}
	out, err := snap.Value.native.InspectPanel(ctx, selection)
	if err != nil {
		return empty, err
	}
	latest, err := h.Snapshot(ctx)
	if err != nil {
		return empty, err
	}
	if latest.Stale || latest.Cursor != after {
		return empty, store.ErrCursor
	}
	return out, nil
}
