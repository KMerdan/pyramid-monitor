package pyramid

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"slices"
)

// A runtime with this reply describes one committed state at once. It checks
// its lock, sources, proofs and private checkpoints before and after reading,
// and applies every rule of validate. The separate queries remain for other
// runtimes and for plans it refuses.
const snapshotSchema = "pyramid-snapshot-v1"

// errRefused reports a plan or a size that does not fit into a snapshot. The
// separate queries can still describe the same binding.
var errRefused = errors.New("no Pyramid snapshot for this plan")

// Coverage keeps three facts apart. A plan or repository asks for a minimum,
// the last measurement holds for the present sources or not, and an audit once
// decided something. None of them follows from another.
type Coverage struct {
	// Required is "required", "off" or "unspecified". The last one means that
	// neither the plan nor the repository says anything, not that none applies.
	Required string
	Scope    string // "project" or "changed" if the plan sets a minimum
	Minimum  uint64 // percent
	// Reason is Core's word for the present state. Evidence and the counts
	// are set only by a completed measurement of exactly these sources.
	Reason, Evidence string
	Covered, Total   *uint64
	// Audit is "pass" or "fail" as recorded by Core's coverage writer and
	// "unknown" if the record names another one. It is empty if the last audit
	// recorded no coverage. Older releases never did, and a pass by one of
	// them says nothing about a minimum.
	Audit string
}

// Proofs counts primary nodes that need evidence, by Core's own check of the
// recorded proof against the present sources.
type Proofs struct{ Current, Stale, Missing uint64 }

// Activity counts recorded model requests and accepted results of this plan.
// A nil count is unknown. No record never means that nothing was requested.
type Activity struct {
	Status            string
	Attempts          *uint64
	Results, Unlinked uint64
	Truncated         bool
	Worker            *WorkerUsage
}

// WorkerUsage is a subtotal for one plan, never a list of identifiable requests.
// Pointers distinguish a measured zero from an omitted counter.
type WorkerUsage struct {
	Source    string  `json:"source"`
	Turns     uint64  `json:"turns"`
	Input     *uint64 `json:"input_tokens"`
	Cached    *uint64 `json:"cached_input_tokens"`
	Output    *uint64 `json:"output_tokens"`
	Reasoning *uint64 `json:"reasoning_output_tokens"`
	Total     *uint64 `json:"total_tokens"`
}

func (w *WorkerUsage) valid(attempts *uint64) bool {
	if w == nil {
		return true
	}
	return attempts != nil && w.Source == "codex_app_server" && w.Turns > 0 && w.Turns <= min(*attempts, 4096) &&
		w.Input != nil && w.Cached != nil && w.Output != nil && w.Reasoning != nil && w.Total != nil &&
		*w.Total <= 1<<53-1 && *w.Input <= *w.Total && *w.Output == *w.Total-*w.Input &&
		*w.Cached <= *w.Input && *w.Reasoning <= *w.Output
}

type observation struct {
	Schema, State, Reason string
	Offers                struct {
		Snapshot, Proofs, Activity bool
	} `json:"capabilities"`
	Context nativeContext
	Status  *struct {
		Outcome, Lifecycle              string
		Mode                            string `json:"verification_mode"`
		Progress                        *rawProgress
		Ready, Working, Paused, Blocked []string
		Gates                           []Gate
	}
	Readiness *struct {
		Closure *bool `json:"closure_ready"`
		Focus   *struct {
			Target string
			Ready  *bool
		}
	}
	Frontier *struct {
		Max    int `json:"max_agents"`
		Groups []struct {
			IDs    []string `json:"task_ids"`
			Join   string   `json:"join_gate"`
			Agents int      `json:"recommended_subagents"`
		}
		Serial []string
	}
	Continuation *struct {
		Authority string
		Nodes     []activeRow
	}
	Evidence *struct {
		Proofs   []struct{ Node, Freshness string }
		Coverage *lineCoverage `json:"line_coverage"`
	}
	Activity *struct {
		Status    string
		Attempts  *uint64 `json:"attempt_count"`
		Results   *uint64 `json:"result_count"`
		Unlinked  *uint64 `json:"unlinked_count"`
		Truncated *bool
		Worker    *WorkerUsage `json:"worker_usage"`
	}
	Omitted map[string]*uint64
}

// unavailable is the reply of a snapshot that could not read something. It does
// not say what or why.
func (d observation) unavailable(code int) bool {
	return code == 2 && d.Schema == snapshotSchema && d.Offers.Snapshot && d.State == "retry" && d.Reason == "unavailable"
}

// observe reads the snapshot while no Core command can write. If the reply only
// says "unavailable" and nothing changed, some command can have kept readers
// out for a moment, or it is a lasting fault. Ask once more, then give up until
// the next poll.
func (r *Reader) observe(ctx context.Context, p publication, check func() error) (Snapshot, error) {
	for again := true; ; again = false {
		data, err := r.query(ctx, "--snapshot", "--max-agents", "3")
		code := 0
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			code = failed.ExitCode()
		} else if err != nil {
			return Snapshot{}, err
		}
		if err := check(); err != nil {
			return Snapshot{}, err
		}
		var d observation
		if decode(data, &d) != nil || d.Schema != snapshotSchema || !d.Offers.Snapshot {
			return Snapshot{}, ErrInvalid
		}
		switch {
		case code == 0 && (d.State == "ok" || d.State == "partial"):
			return d.view(p.context, r.config.ActivityDir != "")
		case code == 2 && d.State == "retry" && d.Reason == "changed":
			return Snapshot{}, ErrChanged
		case d.unavailable(code) && again:
		case code == 2 && d.State == "unsupported":
			return Snapshot{}, errRefused
		default:
			return Snapshot{}, ErrInvalid
		}
	}
}

func (d observation) view(c Context, activity bool) (Snapshot, error) {
	s, e := d.Status, d.Evidence
	if s == nil || e == nil || d.Readiness == nil || d.Frontier == nil || d.Continuation == nil || d.Omitted == nil ||
		(d.State == "partial") != (len(d.Omitted) > 0) {
		return Snapshot{}, ErrInvalid
	}
	if d.Context.value() != c {
		return Snapshot{}, ErrChanged
	}
	common := status{Outcome: s.Outcome, Progress: s.Progress, Lifecycle: s.Lifecycle, VerificationMode: s.Mode, ClosureReady: d.Readiness.Closure,
		Ready: s.Ready, Working: s.Working, Paused: s.Paused, Blocked: s.Blocked, Gates: s.Gates, Omitted: d.Omitted}
	view, err := common.view(c)
	if err != nil {
		return Snapshot{}, err
	}
	view.Atomic = true
	view.Omitted = map[string]*uint64{}
	for _, name := range []string{"ready", "working", "paused", "blocked", "gates", "groups", "serial", "continuation", "proofs"} {
		if n, ok := d.Omitted[name]; ok {
			view.Omitted[name] = n
		}
	}
	if err := view.setCoverage(e.Coverage); err != nil {
		return Snapshot{}, err
	}
	// An older plan binds no evidence to its sources. Its empty list says that
	// nothing was checked, not that nothing is missing.
	if d.Offers.Proofs && s.Mode == "candidate-bound" {
		view.Proofs = &Proofs{}
		view.proofRows = make(map[string]string)
		for _, row := range e.Proofs {
			count := map[string]*uint64{"current": &view.Proofs.Current, "stale": &view.Proofs.Stale, "missing": &view.Proofs.Missing}[row.Freshness]
			if count == nil || view.proofRows[row.Node] != "" || !key.MatchString(row.Node) {
				return Snapshot{}, ErrInvalid
			}
			view.proofRows[row.Node] = row.Freshness
			*count++
		}
	}
	if a := d.Activity; activity {
		if view.Activity = (&Activity{Status: "unsupported"}); d.Offers.Activity {
			if a == nil || a.Results == nil || a.Unlinked == nil || *a.Unlinked > *a.Results || a.Truncated == nil || !a.Worker.valid(a.Attempts) ||
				a.Worker != nil && a.Status == "empty" ||
				!slices.Contains([]string{"available", "empty", "partial", "unavailable"}, a.Status) || (a.Attempts == nil) != (a.Status == "unavailable") {
				return Snapshot{}, ErrInvalid
			}
			view.Activity = &Activity{a.Status, a.Attempts, *a.Results, *a.Unlinked, *a.Truncated, a.Worker}
		}
	}
	rows, frontier := d.Continuation.Nodes, d.Frontier
	if d.Continuation.Authority != "reference_only" || rows == nil || frontier.Groups == nil || frontier.Serial == nil {
		return Snapshot{}, ErrInvalid
	}
	focus := d.Readiness.Focus
	if s.Lifecycle != "active" {
		if focus != nil || len(rows) != 0 {
			return Snapshot{}, ErrInvalid
		}
		// The runtime still lists what could start once the plan is restored.
		// Nothing in an archived or completed plan is ready now.
		view.Current.Holds = []string{}
		return view, nil
	}
	if focus != nil {
		if !key.MatchString(focus.Target) || focus.Ready == nil {
			return Snapshot{}, ErrInvalid
		}
		view.Current.Focus = &AuditReadiness{focus.Target, *focus.Ready}
	}
	// This reply has no list of holds or conflicts. Only a claim that its
	// executor reported as blocked is certain. Leave the rest unknown.
	view.Omitted["holds"], view.Omitted["conflicts"] = nil, nil
	for _, row := range rows {
		if row.Saved == nil {
			return Snapshot{}, ErrInvalid
		}
		if row.Health == "blocked" {
			view.Current.Holds = append(view.Current.Holds, row.Node)
		}
	}
	if view.Continuations, err = common.merge(rows); err != nil {
		return Snapshot{}, err
	}
	groups := make([][]string, 0, len(frontier.Groups))
	for _, g := range frontier.Groups {
		// One member stays with the caller. Any other number means that the
		// group lost members on its way and must not be recommended.
		if g.Agents != len(g.IDs)-1 {
			return Snapshot{}, ErrInvalid
		}
		if len(groups) == 0 {
			view.joinGate = g.Join
		}
		groups = append(groups, g.IDs)
	}
	if frontier.Max != 3 {
		return Snapshot{}, ErrInvalid
	}
	return view, common.schedule(&view.Current, groups, frontier.Serial)
}

type lineCoverage struct {
	Schema        string
	Applicability string
	Scope         *string
	Minimum       *uint64
	Current       *struct {
		Valid          *bool
		Reason         string
		Evidence       *string `json:"evidence_ref"`
		Covered, Total *uint64
	}
	Historical *struct {
		Verdict, Writer *string
		Evidence        *string `json:"evidence_ref"`
	}
}

var evidenceRef = regexp.MustCompile("^sha256:[a-f0-9]{64}$")

// Both query paths can identify a test report even when no line counts
// apply. testEvent also checks the latest committed record and its reason.
func (v *Snapshot) setCoverage(lines *lineCoverage) error {
	coverage, err := lines.value()
	if err != nil {
		return err
	}
	v.Coverage, v.testRef = coverage, ""
	if coverage != nil && lines.Current.Evidence != nil && evidenceRef.MatchString(*lines.Current.Evidence) {
		v.testRef = *lines.Current.Evidence
	}
	return nil
}

// value never turns a missing or unknown answer into a pass or an opt-out. A
// reply that contradicts itself is refused as a whole.
func (l *lineCoverage) value() (*Coverage, error) {
	if l == nil {
		return nil, nil
	}
	now, past := l.Current, l.Historical
	if now == nil || past == nil {
		return nil, ErrInvalid
	}
	var c Coverage
	switch l.Applicability {
	case "required", "off", "unspecified":
		c.Required = l.Applicability
	default:
		return nil, nil
	}
	if (l.Scope == nil) != (l.Minimum == nil) || l.Scope != nil && (c.Required != "required" ||
		*l.Scope != "project" && *l.Scope != "changed" || *l.Minimum < 1 || *l.Minimum > 100) {
		return nil, ErrInvalid
	}
	if l.Scope != nil {
		c.Scope, c.Minimum = *l.Scope, *l.Minimum
	}
	c.Reason = now.Reason
	met := now.Reason == "passed" || now.Reason == "no_applicable_lines"
	if met != (now.Valid != nil && *now.Valid) {
		return nil, ErrInvalid
	}
	if met || now.Reason == "below_minimum" {
		n, total := now.Covered, now.Total
		if l.Scope == nil || now.Evidence == nil || !evidenceRef.MatchString(*now.Evidence) || n == nil || total == nil || *n > *total || *total > 1<<40 ||
			(*total == 0) != (now.Reason == "no_applicable_lines") || *total == 0 && c.Scope != "changed" || (*n*100 >= c.Minimum**total) != met {
			return nil, ErrInvalid
		}
		c.Evidence, c.Covered, c.Total = *now.Evidence, n, total
	}
	switch {
	case past.Writer == nil:
		if past.Verdict != nil {
			return nil, ErrInvalid
		}
	case *past.Writer != "pyramid-coverage-v1":
		c.Audit = "unknown"
	case past.Verdict != nil && *past.Verdict == "fail", past.Verdict != nil && *past.Verdict == "pass" && past.Evidence != nil && evidenceRef.MatchString(*past.Evidence):
		c.Audit = *past.Verdict
	default:
		return nil, ErrInvalid
	}
	return &c, nil
}
