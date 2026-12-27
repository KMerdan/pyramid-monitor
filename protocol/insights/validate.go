package insights

import (
	"regexp"
	"slices"
	"time"
)

const maxCount = 1<<53 - 1

var (
	reference = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,23}-[A-Z0-9]{1,24}$`)
	shortHash = regexp.MustCompile(`^[a-f0-9]{12}$`)
	utc       = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$`)
)

func instant(value string) bool {
	if len(value) > 30 || !utc.MatchString(value) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

// Empty fields are omitted by the encoder.
func optional(value string, choices ...string) bool {
	return value == "" || slices.Contains(choices, value)
}

func ref(value string) bool {
	return value == "" || len(value) <= 49 && reference.MatchString(value)
}

// Valid checks the outbound projection before it crosses the socket. Validate
// bounded, typed fields directly so a bad source cannot send arbitrary strings.
func (d *Details) Valid() bool {
	if d == nil || len(d.Events) > 5 || len(d.Series) > 33 ||
		max(d.Version, d.Revision, d.Checkpoint, d.Handoff, d.HiddenSessions) > maxCount {
		return false
	}
	if !optional(d.Lifecycle, "active", "paused", "archived", "completed") ||
		!optional(d.Action, "batch", "serial", "working", "resolve", "paused", "resume", "review", "close", "waiting", "complete", "archived") ||
		!optional(d.Blocker, "conflict", "prerequisite", "capacity", "blocked", "unknown") ||
		!optional(d.Review, "ready", "waiting", "unknown") ||
		!optional(d.SourceCheck, "unknown", "current", "stale") ||
		!optional(d.SavedNext, "resume", "verify", "resolve", "review") ||
		!optional(d.Owner, "planner", "executor", "tester", "advisor", "auditor") ||
		!optional(d.Gate, "disabled", "not_applicable", "unavailable", "stale", "failed", "passed") ||
		!optional(d.Scope, "changed_lines", "project_lines") ||
		!optional(d.Joint, "absent", "waiting", "failed", "passed", "unavailable") ||
		!optional(d.Verification, "pending", "passed", "failed", "unavailable") ||
		!optional(d.Returned, "received", "pending", "unavailable") ||
		!optional(d.Audit, "pending", "passed", "failed", "unavailable") {
		return false
	}
	if !ref(d.Plan) || !ref(d.Outcome) || !ref(d.Task) || !ref(d.Related) || !ref(d.SavedTask) || !ref(d.Affected) || !ref(d.Proof) ||
		d.Commit != "" && !shortHash.MatchString(d.Commit) || d.Branch != "" && !shortHash.MatchString(d.Branch) ||
		d.Deadline != "" && !instant(d.Deadline) {
		return false
	}
	if d.Action == "resume" && (d.SourceCheck != "current" || d.Handoff == 0 || d.Task == "" || d.Task != d.SavedTask) {
		return false
	}
	for _, e := range d.Events {
		if !ref(e.Task) || !instant(e.At) || e.Kind == "" ||
			!optional(e.Kind, "plan.created", "plan.replanned", "plan.restored", "plan.archived", "plan.completed",
				"task.implemented", "task.taken", "task.paused", "task.resumed", "task.reopened", "task.blocked",
				"audit.pending", "audit.pass", "audit.fail") {
			return false
		}
	}
	seen := make(map[[2]string]bool, len(d.Series))
	for _, row := range d.Series {
		if !row.valid() {
			return false
		}
		key := [2]string{row.Dimension, row.Label}
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

func (s Series) valid() bool {
	if s.Label == "" {
		return false
	}
	switch s.Dimension {
	case "phase":
		if !optional(s.Label, "plan", "execute", "test", "audit", "advise", "unclassified") {
			return false
		}
	case "role":
		if !optional(s.Label, "plan", "execute", "check", "advise", "planner", "executor", "tester", "advisor", "auditor", "unclassified") {
			return false
		}
	case "session":
		if !optional(s.Label, "unclassified", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13", "14", "15", "16") {
			return false
		}
	default:
		return false
	}
	for _, n := range [...]*uint64{s.Measured, s.Estimated, s.Document, s.Requests, s.Retries, s.Attempts, s.Successes, s.Samples, s.Omitted} {
		if n != nil && *n > maxCount {
			return false
		}
	}
	if s.Requests != nil && s.Retries != nil && *s.Retries > *s.Requests {
		return false
	}
	if s.Successes == nil && s.Samples == nil && s.Omitted == nil && s.Attempts == nil {
		return true
	}
	if s.Dimension != "role" || s.Label == "unclassified" || (s.Successes == nil) != (s.Samples == nil) {
		return false
	}
	var accounted uint64
	if s.Samples != nil {
		if *s.Samples == 0 || *s.Successes > *s.Samples {
			return false
		}
		accounted = *s.Samples
	}
	if s.Omitted != nil {
		accounted += *s.Omitted
	}
	return s.Attempts == nil || accounted <= *s.Attempts
}
