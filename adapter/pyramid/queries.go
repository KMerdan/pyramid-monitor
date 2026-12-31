package pyramid

import (
	"regexp"
	"slices"

	"github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

// Context is one committed Pyramid publication, in protocol v1 spelling.
type Context struct {
	PlanID       string `json:"plan_id"`
	PlanRevision int    `json:"plan_revision"`
	GraphVersion int    `json:"graph_version"`
	ContextID    string `json:"context_id"`
}

// Snapshot is for the local collector. Only Observations are protocol records.
// Readiness comes from this poll's native queries. RecordedGates retains
// historical decisions, including passes that no longer imply readiness.
type Snapshot struct {
	testRef          string
	Tests            *TestCounts   `json:"-"`
	Panel            *plan.Details `json:"-"`
	proofRows        map[string]string
	names            map[string]string
	reader           *Reader
	published        publication
	proofIDs         map[string][]string
	joinGate         string
	handoffs         map[string]string
	Usage            []usage.Evidence `json:"-"`
	WorktreeID       string
	Progress         *Progress
	Revision         GitRevision
	Context          Context
	Lifecycle        string
	VerificationMode string
	Current          Readiness
	RecordedGates    []Gate
	Continuations    []Continuation
	Observations     []Observation
	// Sidebar observations never supply current tests, readiness or gates.
	// An absent report and a valid report both have an empty issue.
	Measurements       []Measurement `json:"-"`
	MeasurementIssue   string        `json:"-"` // "invalid" or "stale"
	TestHistory        []TestRound   `json:"-"`
	TestHistoryPartial bool          `json:"-"`
	// Atomic says that a single reply described the current state. Otherwise
	// it was put together from several queries on one publication.
	Atomic bool
	// Omitted counts rows that the runtime left out of a list, by list name.
	// A nil count is unknown. A list without an entry is complete.
	Omitted map[string]*uint64
	// Nil if the runtime does not report it. That is never an opt-out, a
	// pass or a zero.
	Coverage *Coverage
	Proofs   *Proofs
	Activity *Activity
	// refused is the build that has no atomic reply for this plan revision.
	refused build
}

// Total adds the rows that are missing from a list to those that are there.
// It is not known if the runtime could not count them.
func (s Snapshot) Total(list string, rows int) (uint64, bool) {
	more, short := s.Omitted[list]
	if !short {
		return uint64(rows), true
	}
	if more == nil {
		return uint64(rows), false
	}
	return uint64(rows) + *more, true
}

type Readiness struct {
	Outcome string
	// Native status includes waiting dependents in Blocked. Holds identifies
	// explicit interventions without retaining free-form reasons. A nil
	// list means this status producer did not supply the distinction.
	Holds                           []string
	Ready, Working, Paused, Blocked []string
	ClosureReady                    bool
	Focus                           *AuditReadiness
	Parallel                        [][]string
	Serial                          []string
	Conflicts                       [][]string
}

type AuditReadiness struct {
	Target string
	Ready  bool
}

type Gate struct {
	ID           string
	Verification string
}

// A checkpoint or handoff proves that a record was saved. Core 5.3.0 has
// no authoritative, read-only source comparison for a formal pause.
type Continuation struct {
	Node             string
	Execution        string
	SavedCheckpoint  bool
	SavedHandoff     bool
	SourceComparison string
}

var (
	key          = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$")
	contextID    = regexp.MustCompile("^CTX-[A-F0-9]{32}$")
	checkpointID = regexp.MustCompile("^[a-f0-9]{64}$")
	handoffID    = regexp.MustCompile("^HANDOFF-[A-Z0-9-]+$")
)

func (c Context) valid() bool {
	return c.PlanRevision > 0 && c.GraphVersion > 0 && key.MatchString(c.PlanID) && contextID.MatchString(c.ContextID)
}

// Decode only selected fields. In particular no guard, owner, next action,
// evidence body, command, path or diagnostic belongs in the collector.
type nativeContext struct {
	PlanID       string `json:"plan_id"`
	PlanRevision int    `json:"plan_revision"`
	GraphVersion int    `json:"graph_version"`
	ID           string
}

func (n nativeContext) value() Context {
	return Context{n.PlanID, n.PlanRevision, n.GraphVersion, n.ID}
}

type response struct {
	Schema       string
	Context      nativeContext
	PlanID       *string `json:"plan_id"`
	Revision     *int
	GraphVersion *int    `json:"graph_version"`
	PlanRevision *int    `json:"plan_revision"`
	ContextID    *string `json:"context_id"`
}

// Replies differ in which identity fields they repeat outside context.
// Compare every repeated value too, even on queries that don't require it.
func (s response) consistent(c Context) bool {
	return s.Context.value() == c && (s.PlanID == nil || *s.PlanID == c.PlanID) &&
		(s.Revision == nil || *s.Revision == c.PlanRevision) && (s.PlanRevision == nil || *s.PlanRevision == c.PlanRevision) &&
		(s.GraphVersion == nil || *s.GraphVersion == c.GraphVersion) && (s.ContextID == nil || *s.ContextID == c.ContextID)
}

func (s response) matches(c Context) bool {
	return s.consistent(c) && s.PlanID != nil && s.Revision != nil && s.GraphVersion != nil
}

type status struct {
	Outcome  string
	Holds    []struct{ Node string }
	Progress *rawProgress
	response
	Lifecycle        string
	VerificationMode string `json:"verification_mode"`
	ClosureReady     *bool  `json:"closure_ready"`
	Focus            *struct {
		Target string
		Ready  *bool
		response
	}
	Ready, Working, Paused, Blocked []string
	Gates                           []Gate
	Suggested                       *struct {
		IDs []string `json:"task_ids"`
	} `json:"suggested_batch"`
	Coverage *lineCoverage `json:"line_coverage"`
	Omitted  map[string]*uint64
}

// short reports whether any of these lists misses rows.
func (s status) short(names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool { _, ok := s.Omitted[name]; return ok })
}

// One query names the saved handoff, the other only says that there is one.
type activeRow struct {
	Node, Execution, Health string
	Checkpoint              string `json:"checkpoint_id"`
	Handoff                 string `json:"handoff_id"`
	Saved                   *bool  `json:"has_handoff"`
}

func (r activeRow) handoff() bool { return r.Handoff != "" || r.Saved != nil && *r.Saved }

type queryFunc func(any, ...string) error

func project(c Context, query queryFunc) (Snapshot, error) {
	var validation struct {
		response
		Valid  bool
		Format int `json:"project_format_version"`
	}
	if err := query(&validation); err != nil {
		return Snapshot{}, err
	}
	if !validation.Valid || validation.Format != 3 {
		return Snapshot{}, ErrInvalid
	}
	if !validation.matches(c) {
		return Snapshot{}, ErrChanged
	}
	var s status
	if err := query(&s, "--status", "--full"); err != nil {
		return Snapshot{}, err
	}
	if !s.matches(c) {
		return Snapshot{}, ErrChanged
	}
	if s.Schema != "pyramid-status-v1" || len(s.Omitted) != 0 {
		return Snapshot{}, ErrInvalid
	}
	view, err := s.view(c)
	if err != nil {
		return Snapshot{}, err
	}
	current := &view.Current
	if s.Coverage != nil && s.Coverage.Schema == "pyramid-coverage-status-v1" {
		if view.Coverage, err = s.Coverage.value(); err != nil {
			return Snapshot{}, err
		}
	}
	if s.Holds != nil {
		current.Holds = make([]string, 0, len(s.Holds))
		blocked := set(s.Blocked)
		for _, row := range s.Holds {
			if !key.MatchString(row.Node) {
				return Snapshot{}, ErrInvalid
			}
			// A status hold can also concern a non-executable outcome.
			if blocked[row.Node] {
				current.Holds = append(current.Holds, row.Node)
				delete(blocked, row.Node)
			}
		}
	}
	if f := s.Focus; f != nil {
		if !f.consistent(c) || f.GraphVersion == nil {
			return Snapshot{}, ErrChanged
		}
		if !key.MatchString(f.Target) || f.Ready == nil {
			return Snapshot{}, ErrInvalid
		}
		current.Focus = &AuditReadiness{f.Target, *f.Ready}
	}
	if s.Lifecycle != "active" {
		if s.Suggested != nil || s.Focus != nil {
			return Snapshot{}, ErrInvalid
		}
		return view, nil
	}

	rows, err := continuations(c, query)
	if err != nil {
		return Snapshot{}, err
	}
	view.Continuations, err = s.merge(rows)
	if err != nil {
		return Snapshot{}, err
	}
	if err := frontier(c, s, current, query); err != nil {
		return Snapshot{}, err
	}
	if len(rows) > 0 {
		again, err := continuations(c, query)
		if err != nil {
			return Snapshot{}, err
		}
		if !slices.Equal(rows, again) {
			return Snapshot{}, ErrChanged
		}
	}
	return view, nil
}

// view checks what both kinds of replies have in common.
func (s status) view(c Context) (Snapshot, error) {
	if s.ClosureReady == nil ||
		(s.Lifecycle != "active" && s.Lifecycle != "archived" && s.Lifecycle != "completed") ||
		(s.VerificationMode != "legacy-unbound" && s.VerificationMode != "candidate-bound") ||
		s.Gates == nil || !validIDs(s.Ready) || !validIDs(s.Working) || !validIDs(s.Paused) || !validIDs(s.Blocked) ||
		s.Outcome != "" && !key.MatchString(s.Outcome) {
		return Snapshot{}, ErrInvalid
	}
	for _, g := range s.Gates {
		if !key.MatchString(g.ID) || (g.Verification != "unverified" && g.Verification != "pending" && g.Verification != "passed" && g.Verification != "failed") {
			return Snapshot{}, ErrInvalid
		}
	}
	if s.Lifecycle != "active" && len(s.Ready)+len(s.Working)+len(s.Paused)+len(s.Blocked) != 0 {
		return Snapshot{}, ErrInvalid
	}
	return Snapshot{Context: c, Lifecycle: s.Lifecycle, VerificationMode: s.VerificationMode, RecordedGates: s.Gates,
		Progress: s.Progress.validated(s.Gates, s.Omitted),
		Current:  Readiness{Outcome: s.Outcome, Ready: s.Ready, Working: s.Working, Paused: s.Paused, Blocked: s.Blocked, ClosureReady: *s.ClosureReady}}, nil
}

func (s status) merge(rows []activeRow) ([]Continuation, error) {
	var result []Continuation
	// Status reports availability. A blocked task can still have working
	// or paused execution in the separate continuation listing.
	availability := make(map[string]string)
	for state, ids := range map[string][]string{"working": s.Working, "paused": s.Paused, "blocked": s.Blocked, "ready": s.Ready} {
		for _, id := range ids {
			if availability[id] != "" {
				return nil, ErrChanged
			}
			availability[id] = state
		}
	}
	required := len(s.Working) + len(s.Paused)
	for _, r := range rows {
		if !key.MatchString(r.Node) ||
			(r.Checkpoint != "" && !checkpointID.MatchString(r.Checkpoint)) ||
			(r.Handoff != "" && !handoffID.MatchString(r.Handoff)) {
			return nil, ErrInvalid
		}
		if (r.Execution != "working" && r.Execution != "paused") || (r.Execution == "paused") != r.handoff() {
			return nil, ErrInvalid
		}
		switch at := availability[r.Node]; {
		case at == r.Execution:
			required--
		case at == "blocked", at == "" && s.short(r.Execution, "blocked"):
		default:
			return nil, ErrChanged
		}
		delete(availability, r.Node)
		result = append(result, Continuation{r.Node, r.Execution, r.Checkpoint != "", r.handoff(), "unknown"})
	}
	if required != 0 && !s.short("continuation") {
		return nil, ErrChanged
	}
	return result, nil
}

func validIDs(ids []string) bool {
	if ids == nil {
		return false
	}
	seen := make(map[string]bool)
	for _, id := range ids {
		if !key.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func continuations(c Context, query queryFunc) ([]activeRow, error) {
	var data struct {
		response
		Authority string
		Nodes     []activeRow
	}
	if err := query(&data, "--continuation"); err != nil {
		return nil, err
	}
	if data.Schema != "pyramid-continuation-v1" || data.Authority != "reference_only" || data.Nodes == nil {
		return nil, ErrInvalid
	}
	if !data.consistent(c) {
		return nil, ErrChanged
	}
	return data.Nodes, nil
}

func frontier(c Context, s status, current *Readiness, query queryFunc) error {
	type task struct{ Task string }
	var data struct {
		response
		Max    int `json:"max_agents"`
		Groups []struct {
			IDs   []string `json:"task_ids"`
			Tasks []task
		}
		Serial    []task `json:"serial_tasks"`
		Conflicts []struct{ Tasks []string }
	}
	if err := query(&data, "--parallel-ready", "--max-agents", "3"); err != nil {
		return err
	}
	if data.Schema != "pyramid-parallel-frontier-v1" || data.Max != 3 || data.Groups == nil || data.Serial == nil || data.Conflicts == nil {
		return ErrInvalid
	}
	if !data.consistent(c) || data.PlanID == nil || data.GraphVersion == nil {
		return ErrChanged
	}
	groups := make([][]string, 0, len(data.Groups))
	for _, g := range data.Groups {
		if len(g.IDs) != len(g.Tasks) {
			return ErrInvalid
		}
		for i, t := range g.Tasks {
			if g.IDs[i] != t.Task {
				return ErrChanged
			}
		}
		groups = append(groups, g.IDs)
	}
	if (s.Suggested == nil) != (len(groups) == 0) || s.Suggested != nil && !slices.Equal(s.Suggested.IDs, groups[0]) {
		return ErrChanged
	}
	serial := make([]string, 0, len(data.Serial))
	for _, t := range data.Serial {
		serial = append(serial, t.Task)
	}
	if err := s.schedule(current, groups, serial); err != nil {
		return err
	}
	ready := set(s.Ready)
	for _, row := range data.Conflicts {
		if !validIDs(row.Tasks) || len(row.Tasks) != 2 {
			return ErrInvalid
		}
		if !ready[row.Tasks[0]] || !ready[row.Tasks[1]] {
			return ErrChanged
		}
		current.Conflicts = append(current.Conflicts, row.Tasks)
	}
	return nil
}

func set(ids []string) map[string]bool {
	all := make(map[string]bool, len(ids))
	for _, id := range ids {
		all[id] = true
	}
	return all
}

// schedule places every ready task exactly once, in one complete group or in
// the serial list. Rows can only be missing where the runtime said so.
func (s status) schedule(current *Readiness, groups [][]string, serial []string) error {
	open := set(s.Ready)
	place := func(id string) bool {
		waiting, listed := open[id]
		open[id] = false
		return waiting || !listed && s.short("ready")
	}
	for _, ids := range groups {
		if !validIDs(ids) || len(ids) < 2 || len(ids) > 3 {
			return ErrInvalid
		}
		for _, id := range ids {
			if !place(id) {
				return ErrChanged
			}
		}
		current.Parallel = append(current.Parallel, ids)
	}
	for _, id := range serial {
		if !key.MatchString(id) {
			return ErrInvalid
		}
		if !place(id) {
			return ErrChanged
		}
		current.Serial = append(current.Serial, id)
	}
	for _, waiting := range open {
		if waiting && !s.short("groups", "serial") {
			return ErrChanged
		}
	}
	return nil
}
