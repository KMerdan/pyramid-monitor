package pyramid

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

// Read display fields in the same bounded publication as the progress counts.
// Never interpret commands, include result bodies or read a task's write scope.
type displayNode struct {
	ID, Title, Selection, Kind string
	Requirements               []string          `json:"source_requirements"`
	Criteria                   []json.RawMessage `json:"acceptance_criteria"`
	Evidence                   []json.RawMessage `json:"required_evidence"`
	Agent                      struct {
		Scopes []string `json:"allowed_write_scope"`
	}
}
type displayEdge struct{ From, To, Type string }

func caption(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s))
	if a := []rune(s); len(a) > 2048 {
		return string(a[:2047]) + "…"
	}
	return s
}
func descriptions(rows []json.RawMessage) []string {
	var out []string
	for _, raw := range rows {
		var entry struct{ Description string }
		if json.Unmarshal(raw, &entry) != nil || caption(entry.Description) == "" {
			return nil
		}
		out = append(out, caption(entry.Description))
	}
	return out
}

func (r *Reader) projectPanel(v *Snapshot, title string, nodes []displayNode, edges []displayEdge) (*plan.Details, error) {
	if title = caption(title); title == "" || len(nodes) > 3000 || len(edges) > 10000 {
		return nil, nil
	}
	var state struct {
		Context string `json:"context_id"`
		Graph   int    `json:"graph_version"`
		Nodes   map[string]struct {
			Execution, Verification, Health string
			Mode                            string          `json:"pause_mode"`
			Deadline                        string          `json:"resume_deadline"`
			Handoff                         string          `json:"active_handoff_id"`
			LastResult                      json.RawMessage `json:"last_result"`
		}
	}
	if err := readJSON(filepath.Join(r.config.Root, ".pyramid", "state.json"), maxFile, &state); err != nil {
		return nil, err
	}
	if state.Context != v.Context.ContextID || state.Graph != v.Context.GraphVersion {
		return nil, ErrChanged
	}
	d := &plan.Details{Title: title, Groups: v.Current.Parallel, Serial: v.Current.Serial, Outcome: v.Current.Outcome, MoreProofs: v.Omitted["proofs"]}
	if v.Coverage != nil {
		d.Coverage = v.Coverage.Required
	}
	index := map[string]int{}
	v.proofIDs = make(map[string][]string)
	var implemented, verified, passed, gates uint64
	for _, n := range nodes {
		if n.Selection != "primary" {
			continue
		}
		rec, ok := state.Nodes[n.ID]
		if _, seen := index[n.ID]; !ok || seen || !key.MatchString(n.ID) || caption(n.Title) == "" || !key.MatchString(n.Kind) || !slices.Contains([]string{"planned", "working", "paused", "implemented", "needs-rework", "superseded"}, rec.Execution) || !slices.Contains([]string{"unverified", "pending", "failed", "passed"}, rec.Verification) {
			return nil, nil
		}
		row := plan.Node{ID: n.ID, Title: caption(n.Title), Kind: n.Kind, Execution: rec.Execution, Verification: rec.Verification, Blocked: slices.Contains(v.Current.Blocked, n.ID),
			Criteria: descriptions(n.Criteria), Evidence: descriptions(n.Evidence), Proof: v.proofRows[n.ID]}
		if len(row.Criteria) != len(n.Criteria) || len(row.Evidence) != len(n.Evidence) {
			return nil, nil
		}
		for _, raw := range n.Evidence {
			var item struct{ ID string }
			if json.Unmarshal(raw, &item) != nil || item.ID == "" {
				return nil, nil
			}
			v.proofIDs[n.ID] = append(v.proofIDs[n.ID], item.ID)
		}
		if rec.Health == "at-risk" || rec.Health == "blocked" {
			row.Health = rec.Health
		}
		if rec.Execution == "paused" && (rec.Mode == "handoff" || rec.Mode == "hold") {
			row.Pause = &plan.Pause{Mode: rec.Mode}
			if at, err := time.Parse(time.RFC3339Nano, rec.Deadline); err == nil {
				row.Pause.Deadline = at.UTC().Format(time.RFC3339Nano)
			}
			if handoffID.MatchString(rec.Handoff) {
				if v.handoffs == nil {
					v.handoffs = map[string]string{}
				}
				v.handoffs[n.ID] = rec.Handoff
			}
		}
		for _, ref := range n.Requirements {
			if caption(ref) == "" {
				return nil, nil
			}
			row.Requirements = append(row.Requirements, caption(ref))
		}
		for _, scope := range n.Agent.Scopes {
			scope = caption(scope)
			path := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(scope, "\\", "/")))
			if filepath.IsAbs(path) || path == ".." || strings.HasPrefix(path, "../") || strings.HasPrefix(path, "~") || strings.Contains(path, ":") || scope == "" {
				continue
			}
			row.Scopes = append(row.Scopes, scope)
		}
		index[n.ID] = len(d.Nodes)
		d.Nodes = append(d.Nodes, row)
		if rec.Verification == "passed" {
			verified++
		}
		if n.Kind == "audit" {
			gates++
			if rec.Verification == "passed" {
				passed++
			}
		}
		switch n.Kind {
		case "research", "contract", "implementation", "integration", "risk-control", "audit":
			if rec.Execution == "implemented" {
				implemented++
			}
		}
	}
	p := v.Progress
	if len(d.Nodes) == 0 || verified != p.Verified || implemented != p.Implemented || gates != p.Gates || passed != p.Passed {
		return nil, nil
	}
	for _, edge := range edges {
		switch edge.Type {
		case "requires", "contract-requires", "integration-requires", "validation-requires":
			i, from := index[edge.From]
			_, to := index[edge.To]
			if from && to {
				d.Nodes[i].Requires = append(d.Nodes[i].Requires, edge.To)
			}
		}
	}
	if _, ok := index[d.Outcome]; !ok {
		d.Outcome = ""
	}
	gate := v.joinGate
	if gate == "" && v.Current.Focus != nil {
		gate = v.Current.Focus.Target
	}
	if i, ok := index[gate]; ok && d.Nodes[i].Kind == "audit" {
		d.Gate = gate
	}
	history := newTestHistory(r.config.Root)
	for _, n := range d.Nodes {
		history.collect(v.WorktreeID, n.ID, state.Nodes[n.ID].LastResult)
	}
	v.TestHistory, v.TestHistoryPartial = history.rows()
	return d, nil
}

func (v *Snapshot) completePanel() {
	d := v.Panel
	ids := map[string]bool{}
	for _, n := range d.Nodes {
		ids[n.ID] = true
	}
	d.Omitted = max(0, len(v.Observations)-512)
	for _, e := range v.Observations[d.Omitted:] {
		ev := plan.Event{Type: strings.TrimPrefix(e.Type, "pyramid."), At: e.Time}
		if ids[e.Data.Subject] {
			ev.Node = e.Data.Subject
		}
		d.Events = append(d.Events, ev)
	}
	for _, tasks := range v.Current.Conflicts {
		d.Conflicts = append(d.Conflicts, plan.Conflict{Tasks: tasks, Reasons: []string{}})
	}
	v.aliasPanel()
}

func (v *Snapshot) aliasPanel() {
	d := v.Panel
	ref := func(id string) string { return plan.Reference(v.WorktreeID, id) }
	names := map[string]string{}
	refs := func(ids []string) []string {
		out := make([]string, len(ids))
		for i, id := range ids {
			out[i] = ref(id)
		}
		return out
	}
	groups := make([][]string, len(d.Groups))
	for i, g := range d.Groups {
		groups[i] = refs(g)
	}
	d.Groups = groups
	d.Gate, d.Outcome = ref(d.Gate), ref(d.Outcome)
	d.Serial = refs(d.Serial)
	for i := range d.Nodes {
		n := &d.Nodes[i]
		id := ref(n.ID)
		if names[id] != "" {
			v.Panel = nil
			return
		}
		names[id] = n.ID
		n.ID = id
		n.Requires = refs(n.Requires)
		n.Requirements = refs(n.Requirements)
	}
	for i := range d.Events {
		d.Events[i].Node = ref(d.Events[i].Node)
	}
	for i := range d.Conflicts {
		d.Conflicts[i].Tasks = refs(d.Conflicts[i].Tasks)
	}
	for _, g := range append(groups, d.Serial) {
		for _, id := range g {
			if names[id] == "" {
				v.Panel = nil
				return
			}
		}
	}
	v.names = names
}
func reasonCodes(raw []string) []string {
	codes := []string{}
	for _, r := range raw {
		code, _, _ := strings.Cut(r, ":")
		switch code {
		case "write-scope-overlap", "dependency-coupling", "shared-assets-without-batch-refresh", "broad-write-scope", "open-scope-drift", "missing-write-scope-for-writing-effect", "missing-impact-coverage", "agent-budget-below-two", "no-parallel-safe-peer-in-wave":
			codes = append(codes, code)
		}
	}
	return codes
}
