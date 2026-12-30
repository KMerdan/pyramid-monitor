package live

import (
	"context"
	"slices"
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
	p.MeterIssues = v.incomplete
	if v.native.WorktreeID != "" {
		c := quality.Current(v.native, v.observed)
		if snap.Stale {
			c.Lines, c.Proofs = nil, nil // they describe the sources at that time
		}
		p.Current = &c
		for _, e := range v.native.Observations {
			p.Active = append(p.Active, e.ID)
		}
		p.Extra = v.native.Usage
	}
	if v.history != nil {
		// The history grant is live only. Use exactly this snapshot's
		// reconciled requests instead of replaying old account counters.
		p.ReplaceHost = true
		p.Extra = append(slices.Clone(p.Extra), v.host...)
	}
	out, err := p.Analyze(ctx, asOf, w)
	select {
	case <-snap.Changed:
		if _, err := h.Snapshot(ctx); err != nil {
			return service.Snapshot{}, err // withdrawn, not replaced
		}
		return service.Snapshot{}, store.ErrCursor
	default:
		return out, err
	}
}
