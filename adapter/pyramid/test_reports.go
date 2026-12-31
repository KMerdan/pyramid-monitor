package pyramid

import (
	"crypto/sha256"
	"fmt"
	"time"
)

// TestSummary is the durable, dated subset of a test report. Run is scoped
// before shortening any display reference. Don't retain raw identifiers,
// paths, the coverage report or the user's log.
type TestSummary struct {
	Run     string `json:"run"`
	Attempt uint64 `json:"attempt"`
	TestCounts
}

type TestReport struct {
	Schema     string      `json:"schema"`
	WorktreeID string      `json:"worktree_id"`
	Source     string      `json:"source"`
	ID         string      `json:"id"`
	Type       string      `json:"type"`
	Time       time.Time   `json:"time"`
	ObservedAt time.Time   `json:"observed_at"`
	Freshness  string      `json:"freshness"`
	Provenance Provenance  `json:"provenance"`
	Data       TestSummary `json:"data"`
}

// CoverageRun joins a supplement to its original publication. Existing core
// observations are immutable, including those saved before report support.
func CoverageRun(worktree, event string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte("core\x00"+worktree+"\x00"+event)))
}

func measurementRun(worktree string, c Context, commit, run string) string {
	key := fmt.Sprintf("measured\x00%s\x00%s\x00%d\x00%d\x00%s\x00%s\x00%s",
		worktree, c.PlanID, c.PlanRevision, c.GraphVersion, c.ContextID, commit, run)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

// TestReports captures only the result linked by the runtime and validated
// imports with their own completion clock. Log rounds lack that clock.
func (v Snapshot) TestReports(observed time.Time) []TestReport {
	var out []TestReport
	add := func(at time.Time, p Provenance, d TestSummary) {
		out = append(out, TestReport{
			Schema: "monitor-observation-v1", WorktreeID: v.WorktreeID,
			Source: "pyramid.tests", Type: "pyramid.test.summary",
			ID:   fmt.Sprintf("%s.%d", d.Run, d.Attempt),
			Time: at.UTC(), ObservedAt: observed.UTC(), Freshness: "current",
			Provenance: p, Data: d,
		})
	}
	if e := v.testEvent(); e != nil && !e.Time.After(observed) {
		add(e.Time, Provenance{"pyramid", "published"},
			TestSummary{CoverageRun(v.WorktreeID, e.ID), 1, e.tests.counts})
	}
	for _, m := range v.Measurements {
		t := m.Tests
		if t == nil || m.runDigest == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339, m.CompletedAt)
		if err != nil || at.After(observed) {
			continue
		}
		add(at, Provenance{t.Format, "measured"},
			TestSummary{m.runDigest, m.Attempt, TestCounts{t.Passed, t.Failed, t.Skipped}})
	}
	return out
}
