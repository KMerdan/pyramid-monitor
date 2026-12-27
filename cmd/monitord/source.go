package main

import (
	"context"
	"encoding/json"
	"flag"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// Keep adapter setup out of the transport. Without a live collector only
// committed event counts are known, with unknown source freshness.
type sourceOptions struct{}

func (sourceOptions) flags(*flag.FlagSet) {}
func (sourceOptions) open(context.Context, []*store.Registration) (service.Source, func(), error) {
	return historySource{}, func() {}, nil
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
