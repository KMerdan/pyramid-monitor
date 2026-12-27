package usage

import (
	"errors"
	"time"
)

const maxCount = 1<<53 - 1 // largest protocol v1 count

func (s Scope) includes(t time.Time) bool {
	return !t.After(s.AsOf) && (s.Start.IsZero() || !t.Before(s.Start) && t.Before(s.End))
}

func (e Evidence) valid() bool {
	if e.Number < 0 || e.Phase != "" && phase(e.Phase) == unclassified {
		return false
	}
	for _, c := range [...]Count{e.Input, e.Output, e.CachedInput, e.ReasoningOutput, e.Tokens} {
		if c.Value < 0 || c.Value > maxCount || !c.Known && c.Value != 0 {
			return false
		}
	}
	switch e.Kind {
	case Request, Turn:
		return e.TurnID != "" && !e.Tokens.Known && e.CachedInput.Value <= e.Input.Value && e.ReasoningOutput.Value <= e.Output.Value
	case Launch:
		return e.PlanID != "" && e.Attempt != ""
	case Receipt, Estimate, Document:
		return e.PlanID != ""
	}
	return false
}

type key struct{ source, id string }
type occurrence struct {
	row                Evidence
	freshness          string
	observed           time.Time
	duplicates         int64
	conflict, selected bool
}

// Ignore changes to observation metadata on replay. Use the last observation
// for freshness and resolve ties conservatively.
func (o *occurrence) accept(e Evidence, selected bool) {
	at, freshness := e.ObservedAt, e.Freshness
	e.ObservedAt, e.Freshness = time.Time{}, ""
	e.At = e.At.UTC()
	o.selected = o.selected || selected
	if o.row.ID == "" {
		o.row, o.observed, o.freshness = e, at, freshness
		return
	}
	if o.row != e {
		o.conflict = true
		return
	}
	o.duplicates++
	if at.After(o.observed) {
		o.observed, o.freshness = at, freshness
	} else if at.Equal(o.observed) {
		o.freshness = worse(o.freshness, freshness)
	}
}

// Analyze reconciles all supplied evidence through the fixed clock before
// filtering contributions to the requested interval. Supply earlier launches
// and all available deltas even for a window that cuts across a turn.
func Analyze(scope Scope, rows []Evidence) (Report, error) {
	if scope.WorktreeID == "" || scope.AsOf.IsZero() || scope.Start.IsZero() != scope.End.IsZero() ||
		!scope.Start.IsZero() && !scope.Start.Before(scope.End) {
		return Report{}, errors.New("usage requires a worktree, fixed clock and valid interval")
	}

	report := Report{Excluded: make(map[string]int64)}
	seen := make(map[key]*occurrence)
	x := index{
		attempt: links{}, turn: links{}, counters: map[string]*counters{},
		foreignTurns: map[string]bool{}, foreignAttempts: map[string]bool{},
	}
	for _, e := range rows {
		if e.At.After(scope.AsOf) {
			continue
		}
		selected := scope.includes(e.At)
		untimed := e.Kind == Receipt && e.At.IsZero() && !e.ObservedAt.IsZero()
		if untimed {
			// An undated receipt can inform attribution only after it
			// has been observed. Never assign an occurrence date to it.
			if e.ObservedAt.After(scope.AsOf) {
				continue
			}
			selected = scope.Start.IsZero()
		}
		if e.WorktreeID != scope.WorktreeID {
			if selected {
				report.Excluded["foreign_worktree"]++
			}
			continue
		}
		if e.Source == "" || e.ID == "" || e.At.IsZero() && !untimed {
			report.Excluded["invalid_evidence"]++
			continue
		}
		if e.Freshness != "stale" && e.Freshness != "current" {
			e.Freshness = "unknown"
		}
		k := key{e.Source, e.ID}
		if seen[k] == nil {
			seen[k] = new(occurrence)
		}
		seen[k].accept(e, selected)
		if seen[k].conflict {
			// Even if neither variant contributes to the ledger, both
			// sets of disputed join keys must block attribution.
			x.dispute(seen[k].row)
			x.dispute(e)
		}
	}

	var selected []Evidence
	for _, o := range seen {
		e := o.row
		e.Freshness = o.freshness
		reason := ""
		switch {
		case o.conflict:
			reason = "conflicting_replay"
		case !e.valid():
			reason = "invalid_evidence"
		case e.PlanID != "" && e.PlanID != scope.PlanID:
			reason = "foreign_plan"
			if e.TurnID != "" {
				x.foreignTurns[e.TurnID] = true
			}
			if e.Attempt != "" && (e.Kind == Launch || e.Kind == Receipt) {
				x.foreignAttempts[e.Attempt] = true
			}
		}
		if reason != "" {
			if o.selected {
				report.Excluded[reason]++
			}
			continue
		}
		x.observe(e)
		if o.selected {
			report.Duplicates += o.duplicates
			selected = append(selected, e)
		}
	}

	byPhase, byRole, bySession, bySource, unassigned := dimension{}, dimension{}, dimension{}, dimension{}, dimension{}
	for _, p := range phases {
		byPhase.get(p)
	}
	byModel := dimension{}
	var total bucket
	for _, e := range selected {
		if e.Kind == Turn {
			if reason := x.counters[e.TurnID].problem(); reason != "" {
				report.Excluded[reason]++
			}
			continue
		}
		e, reason := x.match(e)
		total.record(e, reason)
		// All quantities are nonnegative and each row adds at most two
		// v1 counts. Checking the overall series bounds every projection.
		for _, n := range [...]*int64{total.Measured, total.Estimated, total.DocumentTokens, total.Input, total.Output} {
			if n != nil && *n > maxCount {
				return Report{}, errors.New("usage exceeds the protocol count range")
			}
		}
		byPhase.get(phase(e.Phase)).record(e, reason)
		byRole.get(role(e.Role)).record(e, reason)
		bySession.get(sessionLabel(e)).record(e, reason)
		bySource.get(source(e)).record(e, reason)
		if e.Kind == Request {
			byModel.get(ModelGroup(e.Model)).record(e, reason)
		}
		if reason != "" {
			unassigned.get(reason).record(e, reason)
		}
	}
	for reason := range report.Excluded {
		if reason != "foreign_plan" && reason != "foreign_worktree" {
			total.partial = true
		}
	}
	report.Total = total.summary()
	report.ByModel = byModel.summaries()
	report.ByPhase, report.ByRole = byPhase.summaries(), byRole.summaries()
	report.BySession, report.BySource = bySession.summaries(), bySource.summaries()
	report.Unassigned = unassigned.summaries()
	return report, nil
}
