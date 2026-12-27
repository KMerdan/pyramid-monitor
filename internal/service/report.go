package service

import (
	"context"
	"encoding/json"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/offline"
)

// RequestReport requires an exact echo of the calendar window and cutoff.
// An older peer that only supports snapshots cannot answer this request.
func RequestReport(ctx context.Context, home, id string, at time.Time, w Window) (Snapshot, error) {
	var out Snapshot
	if _, _, ok := w.Bounds(); !ok || !key.MatchString(id) || at.IsZero() {
		return out, invalidParams
	}
	err := withClient(ctx, home, id, []string{"report"}, func(c *client) error {
		body, err := c.call("report", "report", map[string]any{"worktree_id": id, "as_of": at.UTC(), "window": w})
		if err != nil {
			return err
		}
		var view reading
		encoded, _ := json.Marshal(body)
		stamp, err := offline.Timestamp(body.str("as_of"))
		if !body.has("kind", "worktree_id", "as_of", "cursor", "metrics", "freshness", "window") ||
			!decode(body["window"]).has("start", "end", "time_zone") || err != nil || !stamp.Equal(at) ||
			json.Unmarshal(encoded, &view) != nil || view.Window == nil || *view.Window != w ||
			!view.valid() || !metricFields(body["metrics"]) {
			return invalidRequest
		}
		out = view.Snapshot
		return nil
	})
	return out, err
}

// Valid applies the same v1 reading limits to an offline projection.
func (s Snapshot) Valid() bool { return s.valid() }
