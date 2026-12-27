package main

import (
	"context"
	"flag"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/history"
	collector "github.com/KMerdan/pyramid-monitor/internal/live"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/internal/weekly"
)

// Keep adapter setup out of the transport. Without a live collector only
// committed event counts are known, with unknown source freshness.
type sourceOptions struct{ collector.Options }

func (o *sourceOptions) flags(fs *flag.FlagSet) {
	for name, kind := range map[string]string{"codex-sessions": "codex", "claude-projects": "claude", "opencode-db": "opencode"} {
		fs.Func(name, "explicitly approved local history source (repeatable)", func(path string) error {
			o.History = append(o.History, history.Source{Kind: kind, Path: path})
			return nil
		})
	}
	fs.StringVar(&o.Runtime, "runtime", "", "trusted Pyramid Task 5.3.0 directory")
	fs.StringVar(&o.Python, "python", "", "absolute trusted interpreter")
	fs.StringVar(&o.CheckpointDir, "checkpoints", "", "private checkpoint base")
	fs.BoolVar(&o.Receipts, "receipts", false, "read scoped Pyramid receipts and estimates")
	fs.StringVar(&o.Account, "codex-home", "", "explicitly approved Orca Codex account for these grants")
}
func (o sourceOptions) open(ctx context.Context, regs []*store.Registration) (service.Source, func(), error) {
	if len(o.History) == 0 && o.Account == "" && o.Runtime == "" && o.Python == "" && o.CheckpointDir == "" && !o.Receipts {
		return historySource{}, func() {}, nil
	}
	return collector.Open(ctx, regs, o.Options)
}

type historySource struct{}

func events(cursor string, at time.Time, count uint64) service.Snapshot {
	return service.Snapshot{
		Cursor: cursor, AsOf: at, Freshness: "unknown",
		Metrics: map[string]service.Metric{"events": {State: "known", Value: &count}},
	}
}

func (historySource) Snapshot(ctx context.Context, r *store.Registration) (service.Snapshot, error) {
	view, err := r.Snapshot(ctx)
	if err != nil {
		return service.Snapshot{}, err
	}
	return events(view.Cursor, time.Now().UTC(), uint64(view.Events)), nil
}

func (historySource) Subscribe(ctx context.Context, r *store.Registration, after string) (<-chan struct{}, func(), error) {
	sub, err := r.Subscribe(ctx, after)
	if err != nil {
		return nil, nil, err
	}
	return sub.Changed, sub.Close, nil
}

func (historySource) Report(ctx context.Context, r *store.Registration, asOf time.Time, w service.Window) (service.Snapshot, error) {
	p, err := weekly.Read(ctx, r, "")
	if err != nil {
		return service.Snapshot{}, err
	}
	return p.Analyze(ctx, asOf, w)
}
