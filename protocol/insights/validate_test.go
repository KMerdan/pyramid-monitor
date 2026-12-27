package insights

import "testing"

func TestBoundedFacts(t *testing.T) {
	const when = "2026-01-03T00:00:00.123456789Z"
	valid := Details{Action: "resume", Task: "API-202", SavedTask: "API-202", Handoff: 1, SourceCheck: "current",
		Branch: "0123456789ab", Proof: "QA-012345678901234567890123", Deadline: when, Version: maxCount,
		Events: []Event{{Kind: "audit.fail", At: when, Task: "CHECK-203"}}}
	if !valid.Valid() || !(&Details{}).Valid() {
		t.Fatal("valid details rejected")
	}
	for _, d := range []Details{
		{Action: "resume", Task: "API-202", SavedTask: "API-203", Handoff: 1, SourceCheck: "current"},
		{Action: "resume", Task: "API-202", SavedTask: "API-202", Handoff: 1, SourceCheck: "stale"},
		{Action: "resume", Task: "API-202", SavedTask: "API-202", SourceCheck: "current"},
		{Lifecycle: "other"}, {Action: "do it"}, {Blocker: "free text"}, {Review: "yes"},
		{SavedNext: "shell"}, {Owner: "Alice"}, {Gate: "success"}, {Scope: "project"},
		{Joint: "unsure"}, {Verification: "no"}, {Returned: "no"}, {Audit: "yes"},
		{Plan: "plan-1"}, {Task: "/project"}, {Related: "REF"}, {SavedTask: "TASK-1\n"},
		{Outcome: "private path"}, {Affected: "TASK name"}, {Proof: "file.txt"}, {Branch: "feature/foo"}, {Commit: "deadbeef"},
		{Deadline: "2026-02-29T00:00:00Z"}, {Deadline: "2026-02-03T00:00:00+00:00"},
		{Deadline: "2026-02-03T00:00:00.1234567890Z"}, {Revision: maxCount + 1}, {HiddenSessions: maxCount + 1},
		{Events: make([]Event, 6)}, {Series: make([]Series, 34)},
		{Events: []Event{{Kind: "private", At: when}}},
		{Events: []Event{{Kind: "audit.pending", At: when, Task: "path/file"}}},
		{Events: []Event{{Kind: "audit.pending", At: "today"}}},
	} {
		if d.Valid() {
			t.Errorf("invalid details accepted: %+v", d)
		}
	}
}

func TestBoundedSeries(t *testing.T) {
	zero, one, two, unsafe := uint64(0), uint64(1), uint64(2), uint64(maxCount+1)
	accepted := []Series{
		{Dimension: "role", Label: "check", Attempts: &two, Successes: &zero, Samples: &one, Omitted: &one},
		{Dimension: "role", Label: "tester", Attempts: &one, Omitted: &one},
		{Dimension: "phase", Label: "plan", Measured: &zero},
		{Dimension: "role", Label: "plan", Requests: &one, Retries: &zero},
		{Dimension: "session", Label: "16", Estimated: &one, EstimatePartial: true},
	}
	if !(&Details{Series: accepted}).Valid() || (&Details{Series: append(accepted, accepted[0])}).Valid() {
		t.Fatal("wrong uniqueness rule for dimension and label")
	}
	for _, row := range []Series{
		{Dimension: "session", Label: "17"}, {Dimension: "phase", Label: "tester"},
		{Dimension: "role", Label: "private"}, {Dimension: "role", Label: ""},
		{Dimension: "phase", Label: "audit", Measured: &unsafe},
		{Dimension: "phase", Label: "test", Requests: &one, Retries: &two},
		{Dimension: "session", Label: "1", Attempts: &one},
		{Dimension: "role", Label: "unclassified", Successes: &one, Samples: &one},
		{Dimension: "role", Label: "auditor", Successes: &one},
		{Dimension: "role", Label: "auditor", Samples: &one},
		{Dimension: "role", Label: "auditor", Successes: &zero, Samples: &zero},
		{Dimension: "role", Label: "auditor", Successes: &two, Samples: &one},
		{Dimension: "role", Label: "auditor", Successes: &one, Samples: &one, Attempts: &one, Omitted: &one},
	} {
		if (&Details{Series: []Series{row}}).Valid() {
			t.Errorf("invalid series accepted: %+v", row)
		}
	}
}
