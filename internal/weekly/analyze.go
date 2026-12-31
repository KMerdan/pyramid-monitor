// Package weekly projects one authorized publication into the v1 numeric
// report. Live collectors and offline replays use the same projection.
package weekly

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/engine"
	"github.com/KMerdan/pyramid-monitor/engine/quality"
	ledger "github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/engine/weekly"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/internal/usage"
)

const maxEvents = 65536
const maxBytes = 32 << 20

var (
	ErrInput = errors.New("invalid, conflicting or out-of-scope report evidence")
	ErrLimit = errors.New("report exceeds the history limit")
	gitHash  = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

// Publication holds private inputs only. Never serialize these join keys.
// Active identifies the exact current event chain, including after a restore.
type Publication struct {
	Worktree, Cursor, Freshness string
	Rows                        []store.Record
	Current                     *quality.Current
	Active                      []string
	Extra                       []ledger.Evidence
	Roles                       map[string]string
	Rejected                    uint64
	MeterIssues                 bool
	ReplaceHost                 bool
}

type observation struct {
	Worktree         string `json:"worktree_id"`
	Source, ID, Type string
	Time             time.Time
	Pyramid          *pyramid.Context
	Data             struct {
		Subject, Outcome string
		pyramid.TestSummary
	}
	Provenance struct {
		Adapter, Basis string
		Attempt        string `json:"attempt_id"`
	}
}

type projection struct {
	events []weekly.Event
	usage  []ledger.Evidence
	plan   string
	gaps   int
}

// Project validated rows. Cached publications can include earlier plans and
// superseded branches. Only active IDs belong to the current native history.
func (p Publication) project(ctx context.Context) (projection, error) {
	var out projection
	active := map[string]bool{}
	for _, id := range p.Active {
		if active[id] {
			return out, ErrInput
		}
		active[id] = true
	}
	coverage := map[string]int{}
	var supplements []weekly.Event
	versions := map[int]bool{}
	roles := 0
	for _, r := range p.Rows {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		var o observation
		if json.Unmarshal(r.Body, &o) != nil || o.Worktree != p.Worktree {
			return out, ErrInput
		}
		if p.ReplaceHost && o.Source == "codex" {
			continue
		}
		m, ok, err := usage.Project(r)
		if err != nil {
			return out, ErrInput
		}
		e := weekly.Event{Observation: engine.Observation{Source: o.Source, ID: o.ID, Type: o.Type, Time: o.Time},
			Subject: o.Data.Subject, Outcome: o.Data.Outcome, Attempt: o.Provenance.Attempt}
		e.Test = o.Type == "ci.test.finished" && o.Provenance.Adapter == "junit" && o.Provenance.Basis == "published"
		if o.Source == "pyramid.tests" {
			s := o.Data.TestSummary
			e.Summary = weekly.TestSummary{Run: s.Run, Attempt: s.Attempt, Passed: s.Passed, Failed: s.Failed, Skipped: s.Skipped}
			if o.Provenance.Basis == "published" {
				supplements = append(supplements, e)
				continue
			}
		}
		if x := o.Pyramid; x != nil && o.Provenance.Adapter == "pyramid" {
			e.Plan = x.PlanID
			if !ok && o.Source == "pyramid.core" && o.Provenance.Basis == "published" {
				e.Workflow = true
				if o.Type == "pyramid.coverage.collected" {
					coverage[pyramid.CoverageRun(p.Worktree, o.ID)] = len(out.events)
				}
				e.Version = uint64(x.GraphVersion)
				if c := p.Current; c != nil {
					e.OutsideCurrent = !active[o.ID]
					if !e.OutsideCurrent {
						if x.PlanID != c.Plan || x.GraphVersion > c.Version || x.PlanRevision > c.Revision || versions[x.GraphVersion] ||
							x.GraphVersion == c.Version && (x.ContextID != c.Context || x.PlanRevision != c.Revision) || o.Time.After(c.At) {
							return out, ErrInput
						}
						versions[x.GraphVersion] = true
					}
				}
			}
		}
		out.events = append(out.events, e)
		if ok {
			if role := p.Roles[o.ID]; o.Source == "pyramid.usage" && role != "" {
				roles++
				m.Role = role
			}
			out.usage = append(out.usage, m)
		}
	}
	// A report linked to a native publication supplies counts for that
	// occurrence. Never invent an extra event or an unlinked approval.
	for _, e := range supplements {
		i, ok := coverage[e.Summary.Run]
		if !ok || !out.events[i].Time.Equal(e.Time) {
			return out, ErrInput
		}
		out.events[i].Summary = e.Summary
	}
	if roles != len(p.Roles) || len(versions) != len(active) {
		return out, ErrInput
	}
	if p.Current != nil {
		out.plan = p.Current.Plan
		out.gaps = p.Current.Version - len(versions)
	}
	for _, e := range p.Extra {
		if e.WorktreeID != p.Worktree {
			return out, ErrInput
		}
		out.usage = append(out.usage, e)
		// An undated receipt can link a turn but has no event date.
		if !e.At.IsZero() {
			kind := "pyramid." + string(e.Kind)
			if e.Kind == ledger.Request || e.Kind == ledger.Turn {
				kind = e.Source + "." + string(e.Kind)
			}
			out.events = append(out.events, weekly.Event{Observation: engine.Observation{
				Source: e.Source, ID: e.ID, Type: kind, Time: e.At}})
		}
	}
	return out, nil
}

func (p Publication) Analyze(ctx context.Context, asOf time.Time, w service.Window) (service.Snapshot, error) {
	var result service.Snapshot
	start, end, ok := w.Bounds()
	if !ok || asOf.IsZero() || p.Worktree == "" {
		return result, ErrInput
	}
	if len(p.Rows)+len(p.Extra) > maxEvents {
		return result, ErrLimit
	}
	if c := p.Current; c != nil && c.Worktree != p.Worktree {
		return result, ErrInput
	}
	x, err := p.project(ctx)
	if err != nil {
		return result, err
	}
	if p.Current != nil && p.Current.At.After(asOf) {
		// Do not use a later poll to reconstruct historical status or
		// choose a workflow plan for host attribution at the cutoff.
		p.Current, p.Freshness = nil, "unknown"
		x.plan, x.gaps = "", 0
	}
	activity, err := weekly.Analyze(p.Worktree, x.events, engine.Window{Start: w.Start, End: w.End, Zone: start.Location(), AsOf: asOf})
	if err != nil {
		return result, ErrInput
	}
	counters, err := ledger.Analyze(ledger.Scope{WorktreeID: p.Worktree, PlanID: x.plan, Start: start, End: end, AsOf: asOf}, x.usage)
	if err != nil {
		return result, ErrInput
	}
	m, err := p.metrics(activity, counters, x.gaps)
	if err != nil {
		return result, err
	}
	return service.Snapshot{AsOf: asOf.UTC(), Cursor: p.Cursor, Freshness: p.Freshness, Metrics: m}, ctx.Err()
}
