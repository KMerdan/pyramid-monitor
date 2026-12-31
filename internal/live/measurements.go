package live

import (
	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

// Keep the private display boundary explicit. No original run keys, full
// revisions, report paths, log lines or raw observations go on the wire.
func measurementDetails(v pyramid.Snapshot) *plan.Measurements {
	if v.Panel == nil || (len(v.Measurements) == 0 && len(v.TestHistory) == 0 && !v.TestHistoryPartial && v.MeasurementIssue == "") {
		return nil
	}
	out := &plan.Measurements{Issue: v.MeasurementIssue, Partial: v.TestHistoryPartial}
	for _, r := range v.Measurements {
		run := plan.Run{ID: r.RunID, Attempt: r.Attempt, At: r.CompletedAt, Task: r.Task}
		if t := r.Tests; t != nil {
			run.Tests = &plan.Tests{Format: t.Format, Counts: plan.Counts{Passed: t.Passed, Failed: t.Failed, Skipped: t.Skipped}}
		}
		if c := r.Coverage; c != nil {
			run.Coverage = &plan.Coverage{Files: c.Files, Scope: c.Scope, Base: c.Base[:min(12, len(c.Base))], Covered: c.Covered, Total: c.Total, Uncovered: c.Uncovered}
		}
		out.Runs = append(out.Runs, run)
	}
	for _, h := range v.TestHistory {
		out.History = append(out.History, plan.Round{Task: h.Task, Round: h.Round, Counts: plan.Counts{Passed: h.Passed, Failed: h.Failed, Skipped: h.Skipped}})
	}
	return out
}
