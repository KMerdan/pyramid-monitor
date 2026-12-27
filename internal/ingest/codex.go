// Package ingest connects authorized adapters to durable worktree registrations.
package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// Counters reads one explicitly selected account or the separately opted-in
// legacy ledger. The caller must authorize the account independently of the
// worktree. Never accept these options from a panel or a project file.
func Counters(ctx context.Context, reg *store.Registration, accountHome string, legacy bool) (codex.Report, error) {

	var report codex.Report
	if reg == nil {
		return report, store.ErrScope
	}
	if err := reg.Check(ctx); err != nil {
		return report, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-reg.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	scope := codex.Scope{Checkout: reg.Root(), WorktreeID: reg.ID(), AccountHome: accountHome, Legacy: legacy}
	rows, report, err := codex.Scan(ctx, scope)
	if err != nil {
		return report, err
	}
	return saveCounters(ctx, reg, rows, report)
}

// Publication appends only observations from a rechecked refresh. The source
// timestamp belongs to the event. The observation clock can change on replay.
func Publication(ctx context.Context, reg *store.Registration, native []pyramid.Observation, counters []codex.Record) error {
	if len(native) > 0 {
		report, err := appendRows(ctx, reg, "pyramid.core", len(native), codex.Report{}, func(i int) (json.RawMessage, []byte, error) {
			item := native[i]
			row, err := json.Marshal(item)
			if err != nil {
				return nil, nil, err
			}
			item.ObservedAt = item.Time
			identity, err := json.Marshal(item)
			return row, identity, err
		})
		if err != nil {
			return err
		}
		if report.Invalid+report.Conflicts > 0 {
			return store.ErrBatch
		}
	}
	if len(counters) > 0 {
		report, err := saveCounters(ctx, reg, counters, codex.Report{})
		if err != nil {
			return err
		}
		if report.Invalid+report.Conflicts > 0 {
			return store.ErrBatch
		}
	}
	return reg.Check(ctx)
}

func saveCounters(ctx context.Context, reg *store.Registration, rows []codex.Record, report codex.Report) (codex.Report, error) {
	return appendRows(ctx, reg, "codex", len(rows), report, func(i int) (json.RawMessage, []byte, error) {
		b, err := rows[i].Observation(reg.ID())
		return b, b, err
	})
}

func appendRows(ctx context.Context, reg *store.Registration, source string, size int, report codex.Report, encode func(int) (json.RawMessage, []byte, error)) (codex.Report, error) {
	after, err := reg.Position(ctx, source)
	if err != nil {
		return report, err
	}
	if size == 0 {
		return report, reg.Check(ctx)
	}

	// Use a digest of each immutable prefix as its position. An unchanged
	// ledger produces no new commit, notification or publication cursor.
	// Insertion out of sort order replays earlier IDs safely inside SQLite.
	sum := sha256.New()
	raw := make([]json.RawMessage, size)
	positions := make([]string, 0, (size+store.MaxRows-1)/store.MaxRows)
	start := 0
	for i := range size {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		var stable []byte
		raw[i], stable, err = encode(i)
		if err != nil {
			return report, err
		}
		sum.Write(stable)
		sum.Write([]byte{'\n'})
		if (i+1)%store.MaxRows == 0 || i+1 == size {
			pos := fmt.Sprintf("%x", sum.Sum(nil))
			positions = append(positions, pos)
			if pos == after {
				start = i + 1
			}
		}
	}
	report.Replayed = start
	for off := start; off < len(raw); off += store.MaxRows {
		batch := store.Batch{Source: source, After: after, Next: positions[off/store.MaxRows], Observations: raw[off:min(off+store.MaxRows, len(raw))]}
		res, err := reg.CommitClean(ctx, batch)
		if err != nil {
			return report, err
		}
		if res.Replayed {
			report.Replayed += len(batch.Observations)
		}
		report.Imported += res.Added
		report.Replayed += res.Duplicates
		report.Invalid += res.Invalid
		report.Conflicts += res.Conflicts
		after = batch.Next
	}
	return report, reg.Check(ctx)
}
