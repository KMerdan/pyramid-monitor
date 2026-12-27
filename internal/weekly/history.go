package weekly

import (
	"context"

	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// Read pins a page sequence to one publication. A live collector passes
// the store cursor captured at commit, preventing a newer chain from being
// combined with an older native status. Never return a truncated history.
func Read(ctx context.Context, r *store.Registration, cursor string) (Publication, error) {
	before, err := r.Snapshot(ctx)
	if err != nil {
		return Publication{}, err
	}
	if cursor != "" && cursor != before.Cursor {
		return Publication{}, store.ErrCursor
	}
	if before.Events > maxEvents {
		return Publication{}, ErrLimit
	}
	p := Publication{Worktree: r.ID(), Cursor: before.Cursor, Freshness: "unknown", Rejected: uint64(before.Invalid + before.Conflicts)}
	var seq int64
	size := 0
	for {
		page, err := r.History(ctx, seq, store.MaxRows)
		if err != nil {
			return Publication{}, err
		}
		for _, row := range page {
			size += len(row.Body)
			if size > maxBytes || len(p.Rows) >= maxEvents {
				return Publication{}, ErrLimit
			}
			p.Rows = append(p.Rows, row)
			seq = row.Sequence
		}
		if len(page) < store.MaxRows {
			break
		}
	}
	after, err := r.Snapshot(ctx)
	if err != nil {
		return Publication{}, err
	}
	if after.Cursor != before.Cursor || int64(len(p.Rows)) != before.Events {
		return Publication{}, store.ErrCursor
	}
	return p, nil
}
