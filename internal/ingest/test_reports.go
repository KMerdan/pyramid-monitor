package ingest

import (
	"context"
	"encoding/json"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// TestReports uses a separate source so adding tests cannot change, or
// conflict with, an already published native workflow observation.
func TestReports(ctx context.Context, reg *store.Registration, reports []pyramid.TestReport) error {
	if len(reports) == 0 {
		return nil
	}
	_, err := appendRows(ctx, reg, "pyramid.tests", len(reports), codex.Report{}, func(i int) (json.RawMessage, []byte, error) {
		item := reports[i]
		row, err := json.Marshal(item)
		if err != nil {
			return nil, nil, err
		}
		item.ObservedAt = item.Time
		identity, err := json.Marshal(item)
		return row, identity, err
	})
	return err
}
