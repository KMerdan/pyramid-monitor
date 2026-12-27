package main

import (
	"context"
	"encoding/json"
	"flag"
	"time"

	collector "github.com/KMerdan/pyramid-monitor/internal/live"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// Keep adapter setup out of the transport. Without a live collector only
// committed event counts are known, with unknown source freshness.
type sourceOptions struct{ collector.Options }

func (o *sourceOptions) flags(fs *flag.FlagSet) {
	fs.StringVar(&o.Runtime, "runtime", "", "trusted Pyramid Task 5.3.0 directory")
	fs.StringVar(&o.Python, "python", "", "absolute trusted interpreter")
	fs.StringVar(&o.CheckpointDir, "checkpoints", "", "private checkpoint base")
	fs.BoolVar(&o.Receipts, "receipts", false, "read scoped Pyramid receipts and estimates")
	fs.StringVar(&o.Account, "codex-home", "", "explicitly approved Orca Codex account for these grants")
}
func (o sourceOptions) open(ctx context.Context, regs []*store.Registration) (service.Source, func(), error) {
	if o.Options == (collector.Options{}) {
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
	start, end, ok := w.Bounds()
	if !ok {
		return service.Snapshot{}, store.ErrBatch
	}
	before, err := r.Snapshot(ctx)
	if err != nil {
		return service.Snapshot{}, err
	}
	var count uint64
	var seq int64
	for {
		page, err := r.History(ctx, seq, store.MaxRows)
		if err != nil {
			return service.Snapshot{}, err
		}
		for _, rec := range page {
			var event struct {
				Time time.Time `json:"time"`
			}
			if err := json.Unmarshal(rec.Body, &event); err != nil {
				return service.Snapshot{}, err
			}
			if !event.Time.Before(start) && event.Time.Before(end) && !event.Time.After(asOf) {
				count++
			}
			seq = rec.Sequence
		}
		if len(page) < store.MaxRows {
			break
		}
	}
	after, err := r.Snapshot(ctx)
	if err != nil {
		return service.Snapshot{}, err
	}
	if after.Cursor != before.Cursor {
		return service.Snapshot{}, store.ErrCursor
	}
	return events(before.Cursor, asOf, count), nil
}
