// Package usage projects validated, private store history into the pure usage
// engine, and its output into bounded v1 metric names.
package usage

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	ledger "github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// Only fields needed after validation by store.Commit. Unknown observation
// types, including workflow activity and CI counters, convey no usage.
type observation struct {
	Schema, Source, ID, Type, Freshness string
	WorktreeID                          string `json:"worktree_id"`
	Time                                time.Time
	ObservedAt                          time.Time `json:"observed_at"`
	Provenance                          struct {
		Adapter, Basis string
		Attempt        string `json:"attempt_id"`
		Evidence       string `json:"evidence_id"`
	}
	Pyramid *struct {
		PlanID string `json:"plan_id"`
	}
	Data struct {
		Phase, Subject string
		Input          *int64 `json:"input_tokens"`
		Output         *int64 `json:"output_tokens"`
	}
}

func count(n *int64) ledger.Count {
	if n == nil {
		return ledger.Count{}
	}
	return ledger.Known(*n)
}

func (o observation) project() (ledger.Evidence, bool) {
	p := o.Provenance
	e := ledger.Evidence{WorktreeID: o.WorktreeID, Source: o.Source, ID: o.ID, At: o.Time, ObservedAt: o.ObservedAt, Freshness: o.Freshness}
	switch o.Source {
	case "codex":
		if p.Adapter != "codex" || p.Basis != "measured" || o.Pyramid != nil || o.Data.Phase != "" || o.Data.Subject != "" {
			return e, false
		}
		switch o.Type {
		case "codex.request":
			e.Kind, e.Session = ledger.Request, p.Evidence
		case "codex.turn":
			e.Kind = ledger.Turn
		default:
			return e, false
		}
		// Codex stores its turn digest in attempt_id. It is not a
		// workflow attempt. Only explicit links can bridge those identities.
		e.TurnID = p.Attempt
		e.Input, e.Output = count(o.Data.Input), count(o.Data.Output)
	case "pyramid.usage", "pyramid.core":
		if p.Adapter != "pyramid" || o.Pyramid == nil {
			return e, false
		}
		e.PlanID, e.Attempt = o.Pyramid.PlanID, p.Attempt
		e.Phase, e.Task = o.Data.Phase, o.Data.Subject
		switch {
		case o.Type == "pyramid.launch" && p.Basis == "published":
			e.Kind, e.TurnID = ledger.Launch, p.Evidence
		case o.Type == "pyramid.receipt" && p.Basis == "published":
			e.Kind = ledger.Receipt
		case (o.Type == "pyramid.estimate" || o.Type == "pyramid.document") && p.Basis == "estimated":
			e.Kind = ledger.Estimate
			if o.Type == "pyramid.document" {
				e.Kind = ledger.Document
			}
			if o.Data.Input != nil && o.Data.Output != nil {
				e.Tokens = ledger.Known(*o.Data.Input + *o.Data.Output)
			} else if e.Kind == ledger.Estimate && o.Data.Input != nil {
				e.Tokens = ledger.Known(*o.Data.Input)
				e.PartialEstimate = true
			}
		default:
			return e, false
		}
	default:
		return e, false
	}
	return e, true
}

// Project extracts the same scoped usage evidence for snapshots and interval reports.
func Project(r store.Record) (ledger.Evidence, bool, error) {
	var o observation
	if err := json.Unmarshal(r.Body, &o); err != nil || o.Schema != "monitor-observation-v1" {
		return ledger.Evidence{}, false, errors.New("invalid stored monitor observation")
	}
	e, ok := o.project()
	return e, ok, nil
}

// Analyze consumes the complete history for an authorized publication. Pass
// zero start and end for snapshots and resolved UTC bounds for reports.
// Extra evidence comes from the same authorized publication, e.g. untimed
// receipt links that cannot be represented as v1 timed observations.
func Analyze(worktreeID, planID string, records []store.Record, start, end, asOf time.Time, extra ...ledger.Evidence) (ledger.Report, error) {
	rows := make([]ledger.Evidence, 0, len(extra))
	rows = append(rows, extra...)
	for _, r := range records {
		e, ok, err := Project(r)
		if err != nil {
			return ledger.Report{}, err
		}
		if ok {
			rows = append(rows, e)
		}
	}
	return ledger.Analyze(ledger.Scope{WorktreeID: worktreeID, PlanID: planID, Start: start, End: end, AsOf: asOf}, rows)
}

// Private retains the two subset counters omitted from v1. Choose this
// representation instead of the corresponding projected record when a
// validated private scan is available to the caller.
func Private(worktreeID string, r codex.Record) (ledger.Evidence, error) {
	raw, err := r.Observation(worktreeID)
	if err != nil {
		return ledger.Evidence{}, err
	}
	var o observation
	if err = json.Unmarshal(raw, &o); err != nil {
		return ledger.Evidence{}, err
	}
	e, ok := o.project()
	if !ok {
		return ledger.Evidence{}, errors.New("unexpected Codex projection")
	}
	e.CachedInput = ledger.Known(r.CachedInput)
	e.ReasoningOutput = ledger.Known(r.ReasoningOutput)
	return e, nil
}
