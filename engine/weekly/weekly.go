// Package weekly separates work observed inside a civil-date interval from
// the independent current status. Inputs belong to one authorized worktree.
package weekly

import (
	"errors"
	"strings"
	"time"

	"github.com/KMerdan/pyramid-monitor/engine"
)

// Event retains only join keys for calculating counts. The adapter validates
// evidence before setting Workflow (native) or Test (published CI).
type Event struct {
	engine.Observation
	Plan, Subject, Outcome, Attempt string
	Version                         uint64
	Workflow, Test, OutsideCurrent  bool
	Summary                         TestSummary
}

// TestSummary describes one dated attempt. The workflow adapter links a
// Core summary to its coverage event. Independent reports remain separate.
type TestSummary struct {
	Run                              string
	Attempt, Passed, Failed, Skipped uint64
}

type TestTotals struct {
	Runs, Attempts, Passed, Failed, Skipped uint64
}

func (t *TestTotals) add(s TestSummary) bool {
	const limit = 1<<53 - 1
	if s.Passed > limit-t.Passed || s.Failed > limit-t.Failed || s.Skipped > limit-t.Skipped {
		return false
	}
	t.Runs++
	t.Passed += s.Passed
	t.Failed += s.Failed
	t.Skipped += s.Skipped
	return true
}

type Activity struct {
	CoreQA, MeasuredQA                                         TestTotals
	Start, End                                                 time.Time
	Events, BeforeStart, OutsideCurrent                        uint64
	Tasks, Delivered, Submissions, Blocked, Reopened, Reworked uint64
	Pending, Passed, Failed, Replans, Restores                 uint64
	TestAttempts, TestsPassed, TestsFailed, TestsSkipped       uint64
	Unlinked, UnlinkedReopens, UnlinkedTests                   uint64
	HasWorkflow, HasTests, BeforeHistory, CutShort             bool
}

type occurrence struct{ source, id string }
type task struct{ plan, subject string }

// Analyze uses the offline engine's time boundaries, inclusive cutoff and
// occurrence identity. Count a task once per plan. Repeated attempts remain
// separate and an earlier submission can establish rework in this interval.
func Analyze(worktree string, events []Event, window engine.Window) (Activity, error) {
	rows := make([]engine.Observation, 0, len(events))
	seen := make(map[occurrence]Event, len(events))
	first := make(map[task]Event)
	var earliest, firstNative time.Time
	for _, e := range events {
		e.Time = e.Time.UTC()
		k := occurrence{e.Source, e.ID}
		if prior, ok := seen[k]; ok {
			if prior != e {
				return Activity{}, errors.New("conflicting weekly evidence")
			}
			continue
		}
		seen[k] = e
		rows = append(rows, e.Observation)
		if e.Time.After(window.AsOf) {
			continue
		}
		if earliest.IsZero() || e.Time.Before(earliest) {
			earliest = e.Time
		}
		if e.Workflow && !e.OutsideCurrent && (firstNative.IsZero() || e.Time.Before(firstNative)) {
			firstNative = e.Time
		}
		if e.Workflow && e.Type == "pyramid.task.implemented" && e.Subject != "" {
			t := task{e.Plan, e.Subject}
			if prior, ok := first[t]; !ok || earlier(e, prior) {
				first[t] = e
			}
		}
	}
	bounds, err := engine.Analyze(engine.Input{Schema: engine.InputSchema, WorktreeID: worktree, Observations: rows}, window)
	if err != nil {
		return Activity{}, err
	}
	// Earlier CI runs or a restored-away branch cannot supply a baseline
	// for the current native history.
	if !firstNative.IsZero() {
		earliest = firstNative
	}
	a := Activity{Start: bounds.Start, End: bounds.End, Events: uint64(bounds.EventCount),
		BeforeHistory: earliest.IsZero() || earliest.After(bounds.Start), CutShort: window.AsOf.Before(bounds.End.Add(-time.Nanosecond))}
	tasks, delivered, reworked := map[task]bool{}, map[task]bool{}, map[task]bool{}
	attempts := map[occurrence]bool{}
	latest := map[string]TestSummary{}
	for _, e := range seen {
		if e.Time.After(window.AsOf) || !e.Time.Before(a.End) {
			continue
		}
		a.HasWorkflow = a.HasWorkflow || e.Workflow
		a.HasTests = a.HasTests || e.Test
		if e.Time.Before(a.Start) {
			a.BeforeStart++
			continue
		}
		if s := e.Summary; s.Run != "" {
			if e.Workflow {
				a.CoreQA.Attempts++
				if !a.CoreQA.add(s) {
					return Activity{}, errors.New("Core test totals exceed the report limit")
				}
			} else {
				// Select retries only after applying both date bounds and
				// the cutoff. A later attempt cannot rewrite an earlier week.
				a.MeasuredQA.Attempts++
				if s.Attempt > latest[s.Run].Attempt {
					latest[s.Run] = s
				}
			}
		}
		if e.Test {
			if e.Attempt != "" {
				attempts[occurrence{e.Source, e.Attempt}] = true
			} else {
				a.UnlinkedTests++
			}
			switch e.Outcome {
			case "passed":
				a.TestsPassed++
			case "failed":
				a.TestsFailed++
			case "skipped":
				a.TestsSkipped++
			default:
				return Activity{}, errors.New("invalid CI outcome")
			}
		}
		if !e.Workflow {
			continue
		}
		if e.OutsideCurrent {
			a.OutsideCurrent++
		}
		t := task{e.Plan, e.Subject}
		if strings.HasPrefix(e.Type, "pyramid.task.") {
			if e.Subject == "" {
				a.Unlinked++
			} else {
				tasks[t] = true
			}
		}
		switch e.Type {
		case "pyramid.task.implemented":
			a.Submissions++
			if e.Subject != "" {
				delivered[t] = true
			}
		case "pyramid.task.blocked":
			a.Blocked++
		case "pyramid.task.reopened":
			a.Reopened++
			if last, ok := first[t]; ok && earlier(last, e) {
				reworked[t] = true
			} else {
				a.UnlinkedReopens++
			}
		case "pyramid.audit.pending":
			a.Pending++
		case "pyramid.audit.pass":
			a.Passed++
		case "pyramid.audit.fail":
			a.Failed++
		case "pyramid.plan.replanned":
			a.Replans++
		case "pyramid.plan.restored":
			a.Restores++
		}
	}
	for _, s := range latest {
		if !a.MeasuredQA.add(s) {
			return Activity{}, errors.New("independent test totals exceed the report limit")
		}
	}
	a.Tasks = uint64(len(tasks))
	a.Delivered = uint64(len(delivered))
	a.Reworked = uint64(len(reworked))
	a.TestAttempts = uint64(len(attempts))
	return a, nil
}

func earlier(a, b Event) bool {
	return a.Time.Before(b.Time) || a.Time.Equal(b.Time) && a.Version < b.Version
}
