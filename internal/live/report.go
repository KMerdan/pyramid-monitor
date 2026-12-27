package live

import (
	"context"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/quality"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/internal/weekly"
)

// Report reads the existing publication. Never start a second collector or
// infer a historical approval from the current checkout.
func (s *source) Report(ctx context.Context, r *store.Registration, asOf time.Time, w service.Window) (service.Snapshot, error) {
	h := s.bindings[r]
	if h == nil {
		return service.Snapshot{}, store.ErrScope
	}
	snap, err := h.Snapshot(ctx)
	if err != nil {
		return service.Snapshot{}, err
	}
	v := snap.Value
	p, err := weekly.Read(ctx, r, v.historyCursor)
	if err != nil {
		return service.Snapshot{}, err
	}
	p.Cursor, p.Freshness = snap.Cursor, "current"
	if snap.Stale {
		p.Freshness = "stale"
	}
	p.MeterIssues = v.issues.Invalid+v.issues.Conflicts > 0
	if v.native.WorktreeID != "" {
		c := quality.Current(v.native, v.observed)
		p.Current = &c
		for _, e := range v.native.Observations {
			p.Active = append(p.Active, e.ID)
		}
		p.Extra = v.native.Usage
	}
	out, err := p.Analyze(ctx, asOf, w)
	select {
	case <-snap.Changed:
		return service.Snapshot{}, store.ErrCursor
	default:
		return out, err
	}
}
