package weekly

import (
	"strconv"

	"github.com/KMerdan/pyramid-monitor/engine/quality"
	ledger "github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/engine/weekly"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/usage"
)

func known(n uint64) service.Metric { return service.Metric{State: "known", Value: &n} }
func unknown(reason string) service.Metric {
	return service.Metric{State: "unavailable", Reason: reason}
}
func flag(v bool) service.Metric {
	if v {
		return known(1)
	}
	return known(0)
}
func subtotal(n uint64, available, partial bool) service.Metric {
	if !available {
		return unknown("not_collected")
	}
	if partial {
		if n == 0 {
			return unknown("incomplete")
		}
		return service.Metric{State: "partial", Reason: "incomplete", Value: &n}
	}
	return known(n)
}

var statusKeys = []string{"implemented", "verified", "blocked", "released", "proof", "coverage_bp", "criteria_bp"}

func (p Publication) metrics(a weekly.Activity, u ledger.Report, gaps int) (map[string]service.Metric, error) {
	current := p.Current != nil
	gap := gaps != 0 || p.Rejected != 0
	incomplete := a.CutShort || a.BeforeHistory || gap || p.Freshness != "current" || p.MeterIssues ||
		a.Unlinked+a.UnlinkedReopens+a.UnlinkedTests != 0 || u.Total.Coverage == "partial"
	if !current || p.Current.At.Before(a.End) || len(u.Excluded) > 0 {
		incomplete = true
	}
	m := map[string]service.Metric{
		"events":                    known(a.Events),
		"window.empty":              flag(a.Events == 0),
		"window.cut_short":          flag(a.CutShort),
		"window.incomplete":         flag(incomplete),
		"history.starts_late":       flag(a.BeforeHistory),
		"history.before_start":      known(a.BeforeStart),
		"history.rejected":          known(p.Rejected),
		"history.outside_current":   subtotal(a.OutsideCurrent, current, false),
		"history.missing_versions":  subtotal(uint64(gaps), current, false),
		"activity.unlinked_tasks":   known(a.Unlinked),
		"activity.unlinked_reopens": known(a.UnlinkedReopens),
		"current.observed_ms":       unknown("not_collected"),
		"current.git_head_48":       unknown("not_collected"),
		"current.plan_revision":     unknown("not_collected"),
	}
	for name, value := range map[string]uint64{
		"activity.tasks": a.Tasks, "activity.delivered": a.Delivered, "activity.submissions": a.Submissions,
		"activity.blocked": a.Blocked, "activity.reopened": a.Reopened, "activity.reworked": a.Reworked,
		"activity.replans": a.Replans, "activity.restores": a.Restores,
		"audit.pending": a.Pending, "audit.passed": a.Passed, "audit.failed": a.Failed,
	} {
		partial := gap || a.Unlinked != 0 && (name == "activity.tasks" || name == "activity.delivered") ||
			a.UnlinkedReopens != 0 && name == "activity.reworked"
		m[name] = subtotal(value, a.HasWorkflow, partial)
	}
	for name, value := range map[string]uint64{"qa.attempts": a.TestAttempts, "qa.passed": a.TestsPassed, "qa.failed": a.TestsFailed, "qa.skipped": a.TestsSkipped} {
		m[name] = subtotal(value, a.HasTests, p.Rejected != 0 || a.UnlinkedTests > 0 && name == "qa.attempts")
	}
	// Optional groups are absent on older peers and when no dated
	// attempt from that source is in this interval. Zero is a test result.
	for prefix, totals := range map[string]weekly.TestTotals{"core_qa.": a.CoreQA, "measured_qa.": a.MeasuredQA} {
		if totals.Attempts == 0 {
			continue
		}
		for name, n := range map[string]uint64{
			"attempts": totals.Attempts, "passed": totals.Passed, "failed": totals.Failed, "skipped": totals.Skipped,
		} {
			m[prefix+name] = subtotal(n, true, p.Rejected != 0)
		}
		if prefix == "measured_qa." {
			m[prefix+"runs"] = subtotal(totals.Runs, true, p.Rejected != 0)
		}
	}
	for _, key := range statusKeys {
		m["current."+key] = unknown("not_collected")
	}
	if c := p.Current; c != nil {
		s, err := quality.Analyze(*c, nil)
		if err != nil {
			return nil, ErrInput
		}
		for _, key := range statusKeys {
			name := key
			if key == "proof" {
				name = "current_proof"
			}
			q := s.Metrics[name]
			m["current."+key] = service.Metric{State: q.State, Reason: q.Reason, Value: q.Value}
		}
		if ms := c.At.UnixMilli(); ms >= 0 {
			m["current.observed_ms"] = known(uint64(ms))
		}
		m["current.plan_revision"] = known(uint64(c.Revision))
		// v1 counts are exact up to 53 bits. Keep only the 48-bit observed
		// prefix, never a branch, path or inferred association with an audit.
		if p.Freshness == "current" && gitHash.MatchString(c.Commit) {
			head, _ := strconv.ParseUint(c.Commit[:12], 16, 48)
			m["current.git_head_48"] = known(head)
		}
	}
	var excluded uint64
	for _, n := range u.Excluded {
		excluded += uint64(n)
	}
	m["usage.excluded"] = known(excluded)
	metrics := usage.Metrics
	if p.ReplaceHost {
		metrics = usage.ObservedMetrics
	}
	for k, q := range metrics(u) {
		if p.MeterIssues || p.Rejected > 0 {
			if q.Value != nil {
				q.State = "partial"
			}
			q.Reason = "incomplete"
		}
		if k == "usage_tasks" {
			k = "tasks"
		}
		m["usage."+k] = service.Metric{State: q.State, Reason: q.Reason, Value: q.Value}
	}
	return m, nil
}
