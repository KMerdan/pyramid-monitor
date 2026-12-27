// Package live composes the opt-in native observer, counters, projections,
// scheduler and authorized v1 service. Collectors never accept client paths.
package live

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	ledger "github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/internal/ingest"
	"github.com/KMerdan/pyramid-monitor/internal/quality"
	"github.com/KMerdan/pyramid-monitor/internal/refresh"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/internal/usage"
	"github.com/KMerdan/pyramid-monitor/protocol/insights"
)

type Options struct {
	Runtime, Python, CheckpointDir, Account string
	Receipts                                bool
}
type sample struct {
	insights      *insights.Details
	native        pyramid.Snapshot
	counters      []codex.Record
	issues        codex.Report
	metrics       map[string]service.Metric
	observed      time.Time
	historyCursor string
}
type source struct {
	ctx      context.Context
	bindings map[*store.Registration]*refresh.Binding[sample]
}

func Open(parent context.Context, regs []*store.Registration, opts Options) (service.Source, func(), error) {
	return start(parent, regs, opts, refresh.Config{})
}
func start(parent context.Context, regs []*store.Registration, opts Options, cfg refresh.Config) (service.Source, func(), error) {
	native := opts.Runtime != ""
	if len(regs) == 0 || native != (opts.Python != "") || native != (opts.CheckpointDir != "") || !native && (opts.Receipts || opts.Account == "") {
		return nil, nil, errors.New("choose a complete trusted runtime or an approved local counter scope")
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
		in := refresh.Inputs{Python: opts.Python, Runtime: opts.Runtime, CheckpointDir: opts.CheckpointDir}
		meter := codex.Scope{WorktreeID: reg.ID(), Checkout: reg.Root(), AccountHome: opts.Account}
		if opts.Account != "" {
			in.MeterDir, err = meter.Location()
			if err != nil {
				stop()
				return nil, nil, err
			}
		}
		adapter := pyramid.Config{WorktreeID: reg.ID(), Root: reg.Root(), Python: opts.Python, Runtime: opts.Runtime, CheckpointDir: opts.CheckpointDir, CollectUsage: opts.Receipts}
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
				out.native, err = reader.Read(ctx, time.Now().UTC())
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
			out.observed = time.Now().UTC()
			err := out.prepare(ctx, reg.ID())
			return out, err
		}
		commit := func(ctx context.Context, v *sample) error {
			if err := ingest.Publication(ctx, reg, v.native.Observations, v.counters); err != nil {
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
	evidence := make([]ledger.Evidence, 0, len(v.counters)+len(v.native.Usage))
	evidence = append(evidence, v.native.Usage...)
	for _, r := range v.counters {
		if err := ctx.Err(); err != nil {
			return err
		}
		e, err := usage.Private(id, r)
		if err != nil {
			return err
		}
		evidence = append(evidence, e)
	}
	report, err := usage.Analyze(id, v.native.Context.PlanID, nil, time.Time{}, time.Time{}, v.observed, evidence...)
	if err != nil {
		return err
	}
	for k, x := range usage.Metrics(report) {
		if v.issues.Invalid+v.issues.Conflicts > 0 {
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
	describeUsage(detail, report, v.issues.Invalid+v.issues.Conflicts > 0)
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
	out := service.Snapshot{Cursor: snap.Cursor, AsOf: snap.Value.observed, Freshness: "current", Metrics: snap.Value.metrics, Insights: snap.Value.insights}
	if snap.Stale {
		out.Freshness = "stale"
		out.Insights = nil
		out.Metrics = maps.Clone(out.Metrics)
		for _, key := range []string{"current_proof", "released", "linked_revision", "coverage_bp"} {
			if _, ok := out.Metrics[key]; ok {
				out.Metrics[key] = service.Metric{State: "unavailable", Reason: "incomplete"}
			}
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
	go func() {
		defer close(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.Done():
				return
			case <-snap.Changed:
				next, err := h.Snapshot(ctx)
				if err != nil {
					return
				}
				snap = next
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}()
	return ch, cancel, nil
}
