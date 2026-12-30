// Package quality derives scoped, reproducible delivery metrics. It has no
// authority to approve work, verify a candidate or infer a release.
package quality

import (
	"errors"
	"regexp"
	"slices"
	"time"
)

type Scope struct {
	Worktree, Plan, Context, BranchKey, Commit string
	Revision, Version                          int
}

// Reference contains opaque identifiers only. OccurredAt is the event clock.
// ObservedAt is when the adapter saw this evidence.
type Reference struct {
	Worktree, Plan, Context, ID string
	Revision, Version           int
	OccurredAt, ObservedAt      time.Time
}
type Event struct {
	Reference
	Kind, Subject, Role, Result string
	Automated                   bool
	ModelMillis                 *uint64
}
type Fraction struct{ Part, Total uint64 }
type Progress struct {
	Implemented, Verified Fraction
}
type Current struct {
	Scope
	At time.Time
	// Nil if the runtime could not say how many.
	Blocked  *uint64
	Progress *Progress
	// Optional evidence applies only to the exact candidate below.
	Evidence *Evidence
	// Requirements documented in the current plan, independent of test coverage.
	Criteria *Fraction
	// Lines and Proofs are the runtime's own check of the present sources. They
	// name no commit, approve nothing and are nil if it does not offer them.
	Lines  *Lines
	Proofs *Proofs
}

// Lines describes a gate on line coverage. What is required, what the present
// sources measure and what an audit once decided are independent facts.
type Lines struct {
	Required string // "required", "off" or "unspecified"
	Minimum  uint64 // percent, 0 if the plan sets none
	Reason   string // the runtime's word for the present measurement
	Measured *Fraction
	Audit    string // "pass", "fail", "unknown" if the writer is not known, or empty
}

// Proofs counts nodes that need evidence. Unlisted is set if some are missing.
type Proofs struct {
	Current, Stale, Missing uint64
	Unlisted                bool
}
type Evidence struct {
	Scope
	ID            string
	At            time.Time
	SourceCurrent bool
	Coverage      *Fraction
	Gate          string
	Released      *bool
}
type Metric struct {
	State, Reason          string
	Value                  *uint64
	Numerator, Denominator *uint64
	Samples, Omitted       int
	References             []Reference
}
type Report struct {
	Scope        Scope
	ObservedAt   time.Time
	Metrics      map[string]Metric
	CoverageGate string
	LinkedCommit string
	// MissingVersions counts gaps in the publication chain. Omitted on
	// each metric separately counts observed records excluded by its rule.
	MissingVersions int
}

var (
	ErrInput = errors.New("invalid or conflicting quality evidence")
	key      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	gitID    = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

const maxCount = 1<<53 - 1

func ptr(v uint64) *uint64 { return &v }
func unknown(reason string, refs ...Reference) Metric {
	return Metric{State: "unavailable", Reason: reason, References: refs}
}
func count(n uint64, refs []Reference) Metric {
	return Metric{State: "known", Value: ptr(n), Samples: len(refs), References: refs}
}
func ratio(f Fraction, refs []Reference) Metric {
	// Emit components, never round a quotient into a count. Basis points are
	// available only for nonempty populations.
	m := Metric{State: "known", Numerator: ptr(f.Part), Denominator: ptr(f.Total), Samples: int(f.Total), References: refs}
	if f.Total == 0 {
		m.State = "unavailable"
		m.Reason = "no_evidence"
	} else {
		m.Value = ptr(f.Part * 10000 / f.Total)
	}
	return m
}
func valid(f Fraction) bool          { return f.Part <= f.Total && f.Total <= 1<<40 }
func clock(t, cutoff time.Time) bool { return !t.IsZero() && !t.After(cutoff) }

func current(c Current) (Report, error) {
	if !key.MatchString(c.Worktree) || !key.MatchString(c.Plan) || !key.MatchString(c.Context) || c.Revision <= 0 || c.Version <= 0 || c.At.IsZero() || c.Blocked != nil && *c.Blocked > maxCount {
		return Report{}, ErrInput
	}
	ref := Reference{Worktree: c.Worktree, Plan: c.Plan, Context: c.Context, ID: "status", Revision: c.Revision, Version: c.Version, ObservedAt: c.At}
	status := []Reference{ref}
	m := map[string]Metric{"blocked": unknown("incomplete", ref)}
	if c.Blocked != nil {
		m["blocked"] = count(*c.Blocked, status)
	}
	r := Report{Scope: c.Scope, ObservedAt: c.At, Metrics: m, CoverageGate: "unconfirmed"}
	for _, name := range []string{"implemented", "verified", "implementation_bp", "verification_bp", "criteria_bp", "released", "coverage_bp", "current_proof", "linked_revision"} {
		m[name] = unknown("not_collected", ref)
	}
	if p := c.Progress; p != nil {
		if !valid(p.Implemented) || !valid(p.Verified) {
			return Report{}, ErrInput
		}
		m["implemented"] = count(p.Implemented.Part, status)
		m["verified"] = count(p.Verified.Part, status)
		m["implementation_bp"] = ratio(p.Implemented, status)
		m["verification_bp"] = ratio(p.Verified, status)
	}
	if c.Criteria != nil {
		if !valid(*c.Criteria) {
			return Report{}, ErrInput
		}
		plan := ref
		plan.ID = "plan"
		m["criteria_bp"] = ratio(*c.Criteria, []Reference{plan})
	}
	if err := r.lines(c.Lines, ref); err != nil {
		return Report{}, err
	}
	if err := r.proofs(c.Proofs, ref); err != nil {
		return Report{}, err
	}
	e := c.Evidence
	if e == nil {
		return r, nil
	}
	if e.Scope != c.Scope || !e.SourceCurrent || !gitID.MatchString(c.Commit) || !key.MatchString(c.BranchKey) {
		for _, k := range []string{"released", "coverage_bp", "current_proof", "linked_revision"} {
			m[k] = unknown("incomplete", ref)
		}
		return r, nil
	}
	if !key.MatchString(e.ID) || !clock(e.At, c.At) {
		return Report{}, ErrInput
	}
	proof := ref
	proof.ID = e.ID
	proof.ObservedAt = e.At
	refs := []Reference{proof}
	r.LinkedCommit = c.Commit
	m["linked_revision"] = count(1, refs)
	m["current_proof"] = count(1, refs)
	switch e.Gate {
	case "passed", "failed", "pending":
		r.CoverageGate = e.Gate
	case "", "unconfirmed", "unsupported":
	default:
		return Report{}, ErrInput
	}
	if e.Coverage != nil {
		if !valid(*e.Coverage) {
			return Report{}, ErrInput
		}
		m["coverage_bp"] = ratio(*e.Coverage, refs)
	}
	if e.Released != nil {
		var n uint64
		if *e.Released {
			n = 1
		}
		m["released"] = count(n, refs)
	}
	return r, nil
}

func equal(a, b Event) bool {
	a.ObservedAt = b.ObservedAt
	if a.ModelMillis != nil && b.ModelMillis != nil && *a.ModelMillis == *b.ModelMillis {
		a.ModelMillis = b.ModelMillis
	}
	return a == b
}

// Analyze separates the runtime's current snapshot from the observed history of
// the plan across revisions. Graph sequence, never arrival order, orders audits.
func Analyze(c Current, events []Event) (Report, error) {
	r, err := current(c)
	if err != nil || len(events) > 20000 {
		return Report{}, ErrInput
	}
	if events == nil {
		return r, nil
	}
	index := make(map[string]Event)
	versions := map[int]string{}
	for _, e := range events {
		if e.Worktree != c.Worktree || e.Plan != c.Plan || !key.MatchString(e.ID) || !key.MatchString(e.Context) ||
			e.Revision < 1 || e.Revision > c.Revision || e.Version < 1 || e.Version > c.Version ||
			e.Version == c.Version && (e.Context != c.Context || e.Revision != c.Revision) ||
			e.Subject != "" && !key.MatchString(e.Subject) || !clock(e.OccurredAt, e.ObservedAt) || !clock(e.ObservedAt, c.At) {
			return Report{}, ErrInput
		}
		if id, ok := versions[e.Version]; ok && id != e.ID {
			return Report{}, ErrInput
		}
		versions[e.Version] = e.ID
		if old, ok := index[e.ID]; ok {
			if !equal(e, old) {
				return Report{}, ErrInput
			}
			if !old.ObservedAt.Before(e.ObservedAt) {
				continue
			}
		}
		index[e.ID] = e
	}
	ordered := make([]Event, 0, len(index))
	for _, e := range index {
		ordered = append(ordered, e)
	}
	slices.SortFunc(ordered, func(a, b Event) int { return a.Version - b.Version })
	for i := 1; i < len(ordered); i++ {
		if ordered[i].Revision < ordered[i-1].Revision {
			return Report{}, ErrInput
		}
	}
	// Core commits one event per graph version. Count absent publications
	// only after deduplication. An explicitly empty population differs from
	// a nonempty but interrupted chain.
	if len(ordered) > 0 {
		r.MissingVersions = c.Version - len(ordered)
	}
	derived := make(map[string]Metric)
	history(derived, ordered)
	if err := performance(derived, ordered); err != nil {
		return Report{}, err
	}
	// A gap reduces confidence in history, never in the independent status.
	for key, metric := range derived {
		if r.MissingVersions > 0 {
			metric.State, metric.Reason = "partial", "incomplete"
			if metric.Samples == 0 || metric.Value == nil {
				metric.State, metric.Value = "unavailable", nil
			}
		}
		if len(metric.References) == 0 {
			metric.References = []Reference{{Worktree: c.Worktree, Plan: c.Plan, Context: c.Context, Revision: c.Revision, Version: c.Version, ID: "history", ObservedAt: c.At}}
		}
		r.Metrics[key] = metric
	}
	return r, nil
}
