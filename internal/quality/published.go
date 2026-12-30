// Package quality translates one validated native publication. The engine
// does not import an adapter or perform source I/O.
package quality

import (
	"strings"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	q "github.com/KMerdan/pyramid-monitor/engine/quality"
)

// Current projects the independent native status without inferring it from events.
func Current(p pyramid.Snapshot, observed time.Time) q.Current {
	c := q.Current{
		Scope: q.Scope{Worktree: p.WorktreeID, Plan: p.Context.PlanID, Context: p.Context.ContextID, BranchKey: p.Revision.BranchKey, Commit: p.Revision.Commit, Revision: p.Context.PlanRevision, Version: p.Context.GraphVersion},
		At:    observed.UTC(),
	}
	if n, ok := p.Total("blocked", len(p.Current.Blocked)); ok {
		c.Blocked = &n
	}
	if v := p.Coverage; v != nil {
		c.Lines = &q.Lines{Required: v.Required, Minimum: v.Minimum, Reason: v.Reason, Audit: v.Audit}
		if v.Covered != nil && v.Total != nil {
			c.Lines.Measured = &q.Fraction{Part: *v.Covered, Total: *v.Total}
		}
	}
	if v := p.Proofs; v != nil {
		_, short := p.Omitted["proofs"]
		c.Proofs = &q.Proofs{Current: v.Current, Stale: v.Stale, Missing: v.Missing, Unlisted: short}
	}
	if g := p.Progress; g != nil {
		c.Progress = &q.Progress{Implemented: q.Fraction{Part: g.Implemented, Total: g.Executable}, Verified: q.Fraction{Part: g.Verified, Total: g.Primary}}
		c.Criteria = &q.Fraction{Part: g.WithCriteria, Total: g.Executable}
	}
	return c
}

func Analyze(p pyramid.Snapshot, observed time.Time) (q.Report, error) {
	c := Current(p, observed)
	var events []q.Event
	if p.Observations != nil {
		events = make([]q.Event, 0, len(p.Observations))
	}
	for _, x := range p.Observations {
		if x.Schema != "monitor-observation-v1" || x.Source != "pyramid.core" || x.Provenance.Basis != "published" || x.Provenance.Adapter != "pyramid" ||
			!strings.HasPrefix(x.Type, "pyramid.") {
			return q.Report{}, q.ErrInput
		}
		events = append(events, q.Event{
			Reference: q.Reference{Worktree: x.WorktreeID, Plan: x.Pyramid.PlanID, Context: x.Pyramid.ContextID, Revision: x.Pyramid.PlanRevision, Version: x.Pyramid.GraphVersion, ID: x.ID, OccurredAt: x.Time, ObservedAt: x.ObservedAt},
			Kind:      strings.TrimPrefix(x.Type, "pyramid."), Subject: x.Data.Subject,
		})
	}
	return q.Analyze(c, events)
}
