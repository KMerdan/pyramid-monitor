package live

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/engine/quality"
	"github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/protocol/insights"
)

// Publish conventional numbered plan and task references only. Never
// forward arbitrary labels, prompts, actor names, checkpoints or Git paths.
var numbered = regexp.MustCompile("^(PLAN|OUTCOME|TASK|RESEARCH|GATE)-[0-9]{1,10}$")

func alias(scope, id string) string {
	if id == "" || numbered.MatchString(id) {
		return id
	}
	return fmt.Sprintf("REF-%X", sha256.Sum256([]byte(scope+"\x00"+id)))[:14]
}
func known(v uint64) service.Metric { return service.Metric{State: "known", Value: &v} }

// This summary describes the native frontier. It never schedules a task or
// treats a recorded gate or an implementation count as current acceptance.
func describe(d *insights.Details, m map[string]service.Metric, p pyramid.Snapshot, q quality.Report) {
	ref := func(id string) string { return alias(p.WorktreeID, id) }
	d.Plan = ref(p.Context.PlanID)
	d.Revision = uint64(p.Context.PlanRevision)
	d.Version = uint64(p.Context.GraphVersion)
	d.Lifecycle = p.Lifecycle
	if len(p.Revision.Commit) >= 12 {
		d.Commit = p.Revision.Commit[:12]
	}
	if len(p.Revision.BranchKey) >= 12 {
		d.Branch = p.Revision.BranchKey[:12]
	}
	if g := p.Progress; g != nil {
		m["executable"] = known(g.Executable)
		m["primary"] = known(g.Primary)
		m["declared"] = known(g.WithCriteria)
	}
	c := p.Current
	d.Outcome = ref(c.Outcome)
	if c.Holds != nil {
		m["holds"] = known(uint64(len(c.Holds)))
	}
	m["ready"] = known(uint64(len(c.Ready)))
	m["working"] = known(uint64(len(c.Working)))
	m["paused"] = known(uint64(len(c.Paused)))
	m["conflicts"] = known(uint64(len(c.Conflicts)))
	m["gates"] = known(uint64(len(p.RecordedGates)))
	var passed uint64
	for _, g := range p.RecordedGates {
		if g.Verification == "passed" {
			passed++
		}
	}
	m["recorded_passes"] = known(passed)
	var task string
	if c.Focus != nil {
		d.Review = "waiting"
		if c.Focus.Ready {
			d.Review = "ready"
		}
		d.Affected = ref(c.Focus.Target)
	}
	switch {
	case p.Lifecycle == "completed":
		d.Action = "complete"
	case p.Lifecycle == "archived":
		d.Action = "archived"
	case len(c.Holds) > 0:
		d.Action, d.Blocker, task = "resolve", "blocked", c.Holds[0]
	case c.Focus != nil && c.Focus.Ready:
		d.Action, task = "review", c.Focus.Target
	case len(c.Working) > 0:
		d.Action, task = "working", c.Working[0]
	case len(c.Parallel) > 0 && len(c.Parallel[0]) > 0:
		d.Action, task = "batch", c.Parallel[0][0]
		m["batch_size"] = known(uint64(len(c.Parallel[0])))
	case len(c.Serial) > 0:
		d.Action, task = "serial", c.Serial[0]
	case len(c.Paused) > 0:
		d.Action, task = "paused", c.Paused[0]
	case len(c.Blocked) > 0:
		d.Action, d.Blocker, task = "resolve", "blocked", c.Blocked[0]
		if c.Holds != nil {
			d.Blocker = "prerequisite"
		}
	case c.ClosureReady:
		d.Action = "close"
	default:
		d.Action = "waiting"
	}
	d.Task = ref(task)
	// A conflict elsewhere in the frontier says nothing about this task.
	// Compare native identifiers before assigning any display references.
	if task != "" && d.Blocker == "" {
		for _, pair := range c.Conflicts {
			if len(pair) != 2 || pair[0] == pair[1] || pair[0] == "" || pair[1] == "" {
				continue
			}
			if i := slices.Index(pair, task); i >= 0 {
				d.Blocker, d.Related = "conflict", ref(pair[1-i])
				break
			}
		}
	}
	for _, v := range p.Continuations {
		if v.SavedCheckpoint {
			d.Checkpoint++
		}
		if v.SavedHandoff {
			d.Handoff++
		}
		if (v.SavedHandoff || v.SavedCheckpoint) && (d.SavedTask == "" || task == v.Node) {
			d.SavedTask, d.SourceCheck = ref(v.Node), "unknown"
			if v.SourceComparison == "current" || v.SourceComparison == "stale" {
				d.SourceCheck = v.SourceComparison
			}
			if d.Action == "paused" && task == v.Node && v.SavedHandoff && d.SourceCheck == "current" {
				d.Action = "resume"
			}
		}
	}
	d.Gate = "unavailable"
	if q.CoverageGate == "passed" || q.CoverageGate == "failed" {
		d.Gate = q.CoverageGate
	}
	// A gap can hide a newer audit. Preserve the latest observed audit as
	// history and leave the independent current gate untouched.
	if q.MissingVersions > 0 {
		m["missing_versions"] = known(uint64(q.MissingVersions))
	}
	for i := len(p.Observations) - 1; i >= 0; i-- {
		e := p.Observations[i]
		kind := strings.TrimPrefix(e.Type, "pyramid.")
		if d.Audit == "" {
			switch kind {
			case "audit.pass":
				d.Audit = "passed"
			case "audit.fail":
				d.Audit = "failed"
			case "audit.pending":
				d.Audit = "pending"
			}
		}
		switch kind {
		case "plan.created", "plan.replanned", "plan.restored", "plan.archived", "plan.completed", "task.implemented", "task.taken", "task.paused", "task.resumed", "task.reopened", "task.blocked", "audit.pending", "audit.pass", "audit.fail":
			if len(d.Events) < 5 {
				d.Events = append(d.Events, insights.Event{Kind: kind, Task: ref(e.Data.Subject), At: e.Time.UTC().Format(time.RFC3339Nano)})
			}
		}
	}
	for _, name := range []string{"planner", "executor", "tester", "advisor", "auditor"} {
		attempts := q.Metrics["attempts."+name]
		if attempts.Value == nil || (attempts.State != "known" && attempts.State != "partial") {
			continue
		}
		rate := q.Metrics["success_bp."+name]
		s := insights.Series{Dimension: "role", Label: name, Attempts: attempts.Value,
			Partial: q.MissingVersions > 0 || attempts.State == "partial" || rate.State == "partial"}
		// The engine retains 0/0 components for undecided attempts. Only
		// publish components for an observed, nonempty population.
		if rate.State != "" {
			omitted := uint64(rate.Omitted)
			s.Omitted = &omitted
		}
		if (rate.State == "known" || rate.State == "partial") && rate.Numerator != nil &&
			rate.Denominator != nil && *rate.Denominator > 0 && *rate.Numerator <= *rate.Denominator {
			s.Successes, s.Samples = rate.Numerator, rate.Denominator
		}
		d.Series = append(d.Series, s)
	}
}

func amount(n *int64) *uint64 {
	if n == nil || *n < 0 || *n > 1<<53-1 {
		return nil
	}
	u := uint64(*n)
	return &u
}

func describeUsage(d *insights.Details, r usage.Report, partial bool) {
	add := func(dim, label string, b usage.Summary) {
		i := slices.IndexFunc(d.Series, func(s insights.Series) bool { return s.Dimension == dim && s.Label == label })
		if i < 0 {
			d.Series = append(d.Series, insights.Series{Dimension: dim, Label: label})
			i = len(d.Series) - 1
		}
		s := &d.Series[i]
		s.Measured, s.Estimated, s.Document = amount(b.Measured), amount(b.Estimated), amount(b.DocumentTokens)
		s.Partial = s.Partial || partial || b.Coverage == "partial" || b.Missing["document"] > 0
		s.EstimatePartial = b.Missing["estimate"] > 0
		if b.Requests > 0 {
			s.Requests = amount(&b.Requests)
		}
		if b.Missing["retry"] == 0 {
			s.Retries = amount(b.Retries)
		}
	}
	for _, name := range []string{"plan", "execute", "test", "audit", "advise", "unclassified"} {
		if b, ok := r.ByPhase[name]; ok {
			add("phase", name, b)
		}
	}
	for _, name := range []string{"plan", "execute", "check", "advise", "planner", "executor", "tester", "advisor", "auditor", "unclassified"} {
		if b, ok := r.ByRole[name]; ok {
			add("role", name, b)
		}
	}
	// Numbers are display positions in this reading, never persistent IDs.
	index := 0
	for _, session := range slices.Sorted(maps.Keys(r.BySession)) {
		if session == "unclassified" {
			add("session", "unclassified", r.BySession[session])
			continue
		}
		index++
		if index > 16 {
			d.HiddenSessions++
			continue
		}
		add("session", strconv.Itoa(index), r.BySession[session])
	}
}
