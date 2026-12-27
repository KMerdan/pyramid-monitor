package pyramid

import (
	"regexp"
	"slices"

	"github.com/KMerdan/pyramid-monitor/engine/usage"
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
	CoverageGate                    string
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
	Omitted map[string]int
}

type activeRow struct {
	Node, Execution string
	Checkpoint      string `json:"checkpoint_id"`
	Handoff         string `json:"handoff_id"`
}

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
	if s.Schema != "pyramid-status-v1" || s.ClosureReady == nil || len(s.Omitted) != 0 ||
		(s.Lifecycle != "active" && s.Lifecycle != "archived" && s.Lifecycle != "completed") ||
		(s.VerificationMode != "legacy-unbound" && s.VerificationMode != "candidate-bound") ||
		s.Gates == nil || !validIDs(s.Ready) || !validIDs(s.Working) || !validIDs(s.Paused) || !validIDs(s.Blocked) {
		return Snapshot{}, ErrInvalid
	}
	for _, g := range s.Gates {
		if !key.MatchString(g.ID) || (g.Verification != "unverified" && g.Verification != "pending" && g.Verification != "passed" && g.Verification != "failed") {
			return Snapshot{}, ErrInvalid
		}
	}
	view := Snapshot{Context: c, Lifecycle: s.Lifecycle, VerificationMode: s.VerificationMode, RecordedGates: s.Gates, Progress: s.Progress.validated(s.Gates)}
	current := &view.Current
	*current = Readiness{Ready: s.Ready, Working: s.Working, Paused: s.Paused, Blocked: s.Blocked, ClosureReady: *s.ClosureReady, CoverageGate: "unconfirmed"}
	if s.Outcome != "" && !key.MatchString(s.Outcome) {
		return Snapshot{}, ErrInvalid
	}
	current.Outcome = s.Outcome
	if s.Holds != nil {
		current.Holds = make([]string, 0, len(s.Holds))
		blocked := make(map[string]bool, len(s.Blocked))
		for _, id := range s.Blocked {
			blocked[id] = true
		}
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
		if len(s.Ready)+len(s.Working)+len(s.Paused)+len(s.Blocked) != 0 || s.Suggested != nil || s.Focus != nil {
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
		if (r.Execution != "working" && r.Execution != "paused") || (r.Execution == "paused") != (r.Handoff != "") {
			return nil, ErrInvalid
		}
		if availability[r.Node] != "blocked" {
			if availability[r.Node] != r.Execution {
				return nil, ErrChanged
			}
			required--
		}
		delete(availability, r.Node)
		result = append(result, Continuation{r.Node, r.Execution, r.Checkpoint != "", r.Handoff != "", "unknown"})
	}
	if required != 0 {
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
	ready := make(map[string]bool, len(s.Ready))
	for _, id := range s.Ready {
		ready[id] = true
	}
	for _, g := range data.Groups {
		if !validIDs(g.IDs) || len(g.IDs) < 2 || len(g.IDs) > 3 || len(g.IDs) != len(g.Tasks) {
			return ErrInvalid
		}
		for i, t := range g.Tasks {
			if g.IDs[i] != t.Task || !ready[t.Task] {
				return ErrChanged
			}
			ready[t.Task] = false
		}
		current.Parallel = append(current.Parallel, g.IDs)
	}
	if (s.Suggested == nil) != (len(data.Groups) == 0) || s.Suggested != nil && !slices.Equal(s.Suggested.IDs, data.Groups[0].IDs) {
		return ErrChanged
	}
	for _, t := range data.Serial {
		if !ready[t.Task] {
			return ErrChanged
		}
		ready[t.Task] = false
		current.Serial = append(current.Serial, t.Task)
	}
	for _, unused := range ready {
		if unused {
			return ErrChanged
		}
	}
	for _, row := range data.Conflicts {
		if !validIDs(row.Tasks) || len(row.Tasks) != 2 {
			return ErrInvalid
		}
		for _, task := range row.Tasks {
			if _, exists := ready[task]; !exists {
				return ErrChanged
			}
		}
		current.Conflicts = append(current.Conflicts, row.Tasks)
	}
	return nil
}
