// Package ingest connects authorized adapters to durable worktree registrations.
package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// Counters reads one explicitly selected account or the separately opted-in
// legacy ledger. The caller must authorize the account independently of the
// worktree. Never accept these options from a panel or a project file.
func Counters(ctx context.Context, reg *store.Registration, accountHome string, legacy bool) (codex.Report, error) {
	const source = "codex"
	var report codex.Report
	if reg == nil {
		return report, store.ErrScope
	}
	after, err := reg.Position(ctx, source)
	if err != nil {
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
	if len(rows) == 0 {
		return report, reg.Check(ctx)
	}

	// Use a digest of each immutable prefix as its position. An unchanged
	// ledger produces no new commit, notification or publication cursor.
	// Insertion out of sort order replays earlier IDs safely inside SQLite.
	sum := sha256.New()
	raw := make([]json.RawMessage, len(rows))
	positions := make([]string, 0, (len(rows)+store.MaxRows-1)/store.MaxRows)
	start := 0
	for i, r := range rows {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		raw[i], err = r.Observation(reg.ID())
		if err != nil {
			return report, err
		}
		sum.Write(raw[i])
		sum.Write([]byte{'\n'})
		if (i+1)%store.MaxRows == 0 || i+1 == len(rows) {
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
		res, err := reg.Commit(ctx, batch)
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
