package quality

import (
	"slices"
	"time"
)

func history(m map[string]Metric, events []Event) {
	counts := map[string][]Reference{}
	first := map[string]bool{}
	submitted := map[string]bool{}
	reworked := map[string]bool{}
	var judged, work []Reference
	var pass uint64
	missingSubject, excluded, unlinked := 0, 0, 0
	for i, e := range events {
		ref := e.Reference
		switch e.Kind {
		case "task.implemented":
			counts["submissions"] = append(counts["submissions"], ref)
			if e.Subject == "" {
				unlinked++
				continue
			}
			if !submitted[e.Subject] {
				work = append(work, ref)
			}
			submitted[e.Subject] = true
		case "task.reopened":
			counts["reopened"] = append(counts["reopened"], ref)
			if !submitted[e.Subject] {
				unlinked++
				continue
			}
			if !reworked[e.Subject] {
				work = append(work, ref)
			}
			reworked[e.Subject] = true
		case "audit.pending":
			counts["pending"] = append(counts["pending"], ref)
			excluded++
		case "audit.pass", "audit.fail":
			k := "passed"
			if e.Kind == "audit.fail" {
				k = "failed"
			}
			counts[k] = append(counts[k], ref)
			if e.Subject == "" {
				missingSubject++
				continue
			}
			// A missing publication or an earlier unlinked verdict could
			// contain this subject's actual first review.
			if first[e.Subject] || e.Version != i+1 || missingSubject > 0 {
				excluded++
				continue
			}
			first[e.Subject] = true
			judged = append(judged, ref)
			if k == "passed" {
				pass++
			}
		}
	}
	for _, k := range []string{"submissions", "reopened", "passed", "failed", "pending"} {
		refs := counts[k]
		n := count(uint64(len(refs)), refs)
		m[k] = n
	}
	rate := ratio(Fraction{pass, uint64(len(first))}, judged)
	rate.Omitted = missingSubject + excluded
	if missingSubject > 0 && rate.Value != nil {
		rate.State = "partial"
		rate.Reason = "incomplete"
	}
	m["first_pass_bp"] = rate
	rework := ratio(Fraction{uint64(len(reworked)), uint64(len(submitted))}, work)
	rework.Omitted = unlinked
	if unlinked > 0 && rework.Value != nil {
		rework.State = "partial"
		rework.Reason = "incomplete"
	}
	m["rework_bp"] = rework
}

type interval struct {
	start, end time.Time
	from, to   Reference
}

// Elapsed work is the union of fully observed intervals. Pauses, restored
// contexts and revision changes break an interval. Parallel work overlaps.
func elapsed(events []Event) Metric {
	open := map[string]Event{}
	spans := []interval{}
	omitted, previous := 0, 0
	for _, e := range events {
		if e.Version != previous+1 || e.Kind == "plan.restored" || e.Kind == "plan.replanned" {
			omitted += len(open)
			clear(open)
		}
		previous = e.Version
		starts := e.Kind == "task.taken" || e.Kind == "task.resumed" || e.Kind == "task.reclaimed-expired"
		ends := e.Kind == "task.paused" || e.Kind == "task.implemented" || e.Kind == "task.blocked" || e.Kind == "task.release"
		if !starts && !ends {
			continue
		}
		if e.Subject == "" {
			// An unbound transition could have interrupted any open span.
			omitted += 1 + len(open)
			clear(open)
			continue
		}
		if starts {
			if _, ok := open[e.Subject]; ok {
				omitted++
			}
			open[e.Subject] = e
		} else {
			started, ok := open[e.Subject]
			delete(open, e.Subject)
			if !ok || started.Revision != e.Revision || e.OccurredAt.Before(started.OccurredAt) {
				omitted++
				continue
			}
			spans = append(spans, interval{started.OccurredAt, e.OccurredAt, started.Reference, e.Reference})
		}
	}
	omitted += len(open)
	slices.SortStableFunc(spans, func(a, b interval) int { return a.start.Compare(b.start) })
	result := unknown("no_evidence")
	result.Omitted = omitted
	result.Samples = len(spans)
	if len(spans) == 0 {
		return result
	}
	var total uint64
	var fractions time.Duration
	var end time.Time
	for _, p := range spans {
		result.References = append(result.References, p.from, p.to)
		if !p.end.After(end) {
			continue
		}
		if p.start.Before(end) {
			p.start = end
		}
		// Retain fractions across disjoint spans. Rounding timestamps
		// separately can turn a microsecond across a boundary into 1 ms.
		d := p.end.Sub(p.start)
		total += uint64(d / time.Millisecond)
		fractions += d % time.Millisecond
		end = p.end
	}
	result.Value = ptr(total + uint64(fractions/time.Millisecond))
	result.State = "known"
	result.Reason = ""
	if omitted > 0 {
		result.State = "partial"
		result.Reason = "incomplete"
	}
	return result
}

func performance(m map[string]Metric, events []Event) error {
	m["wall_ms"] = elapsed(events)
	roles := []string{"planner", "executor", "tester", "advisor", "auditor"}
	type samples struct {
		refs, decided []Reference
		success       uint64
	}
	byRole := map[string]*samples{}
	for _, k := range roles {
		byRole[k] = &samples{}
	}
	missing, unmapped, automated := 0, 0, 0
	var millis uint64
	var timed, unknownRoles, checks []Reference
	for _, e := range events {
		// Lifecycle changes alone are not evidence that a persona or model ran.
		if e.Automated {
			automated++
			checks = append(checks, e.Reference)
			continue
		}
		if e.Kind != "agent.attempt" {
			continue
		}
		if e.ModelMillis != nil {
			if *e.ModelMillis > maxCount-millis {
				return ErrInput
			}
			millis += *e.ModelMillis
			timed = append(timed, e.Reference)
		} else {
			missing++
		}
		a := byRole[e.Role]
		if a == nil {
			unmapped++
			unknownRoles = append(unknownRoles, e.Reference)
			continue
		}
		a.refs = append(a.refs, e.Reference)
		if e.Result == "passed" || e.Result == "failed" {
			a.decided = append(a.decided, e.Reference)
			if e.Result == "passed" {
				a.success++
			}
		}
	}
	n := count(millis, timed)
	n.Omitted = missing
	if len(timed) == 0 {
		n.State = "unavailable"
		n.Reason = "not_collected"
		n.Value = nil
	} else if missing > 0 {
		n.State = "partial"
		n.Reason = "incomplete"
	}
	m["model_ms"] = n
	if automated > 0 {
		m["automated_checks"] = count(uint64(automated), checks)
	} else {
		m["automated_checks"] = unknown("not_collected")
	}
	if unmapped > 0 {
		m["unmapped_agents"] = count(uint64(unmapped), unknownRoles)
	} else {
		m["unmapped_agents"] = unknown("no_evidence")
	}
	for _, name := range roles {
		a := byRole[name]
		attempts := count(uint64(len(a.refs)), a.refs)
		if len(a.refs) == 0 {
			attempts = unknown("no_evidence")
		}
		m["attempts."+name] = attempts
		rate := ratio(Fraction{a.success, uint64(len(a.decided))}, a.decided)
		rate.Omitted = len(a.refs) - len(a.decided)
		m["success_bp."+name] = rate
	}
	return nil
}
