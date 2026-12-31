package pyramid

import (
	"context"
	"slices"
	"strings"

	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

// InspectPanel is a bounded, user-initiated lookup on an already published
// view. A private identifier never comes from the caller. Check publication
// and runtime identity on both sides of the native query.
func (v *Snapshot) InspectPanel(ctx context.Context, selection string) (plan.Inspection, error) {
	var out plan.Inspection
	if v.Panel == nil || v.reader == nil {
		return out, ErrInvalid
	}
	check := func() error {
		now, err := v.reader.inspect(ctx)
		if err != nil {
			return err
		}
		if now != v.published {
			return ErrChanged
		}
		return ctx.Err()
	}
	if err := check(); err != nil {
		return out, err
	}
	query := func(dst any, flags ...string) error {
		data, err := v.reader.query(ctx, flags...)
		if err != nil {
			return err
		}
		if err = check(); err != nil {
			return err
		}
		return decode(data, dst)
	}
	return v.selectPanel(selection, query)
}

func (v *Snapshot) selectPanel(selection string, query queryFunc) (plan.Inspection, error) {
	var out plan.Inspection
	ref := func(id string) string { return plan.Reference(v.WorktreeID, id) }
	exists := func(id string) bool { return id != "" && v.names[ref(id)] == id }
	switch selection {
	case "frontier":
		var f struct {
			response
			Max    int `json:"max_agents"`
			Serial []struct {
				Task    string
				Reasons []string
			} `json:"serial_tasks"`
			Conflicts []plan.Conflict
		}
		if err := query(&f, "--parallel-ready", "--max-agents", "3"); err != nil {
			return out, err
		}
		if f.Schema != "pyramid-parallel-frontier-v1" || f.Max != 3 || !f.consistent(v.Context) {
			return out, ErrChanged
		}
		for _, c := range f.Conflicts {
			if len(c.Tasks) == 2 && exists(c.Tasks[0]) && exists(c.Tasks[1]) {
				out.Conflicts = append(out.Conflicts, plan.Conflict{Tasks: []string{ref(c.Tasks[0]), ref(c.Tasks[1])}, Reasons: reasonCodes(c.Reasons)})
			}
		}
		for _, row := range f.Serial {
			if exists(row.Task) {
				out.Links = append(out.Links, plan.Link{ID: ref(row.Task), Values: reasonCodes(row.Reasons)})
			}
		}
		return out, nil
	case "locked":
		var b struct {
			response
			Query string
			Nodes []struct {
				Task string
				By   []string `json:"blocked_by"`
			}
		}
		if err := query(&b, "--blocked"); err != nil {
			return out, err
		}
		if b.Schema != "pyramid-query-v1" || !b.consistent(v.Context) || b.Query != "blocked" {
			return out, ErrChanged
		}
		for _, row := range b.Nodes {
			if !exists(row.Task) {
				continue
			}
			ids := []string{}
			for _, id := range row.By {
				if exists(id) {
					ids = append(ids, ref(id))
				}
			}
			out.Links = append(out.Links, plan.Link{ID: ref(row.Task), Values: ids})
		}
		return out, nil
	}
	kind, alias, _ := strings.Cut(selection, ":")
	id := v.names[alias]
	idx := slices.IndexFunc(v.Panel.Nodes, func(n plan.Node) bool { return n.ID == alias })
	if id == "" || idx < 0 {
		return out, ErrInvalid
	}
	node := &v.Panel.Nodes[idx]
	switch kind {
	case "handoff":
		if node.Pause == nil || v.handoffs[id] == "" {
			return out, ErrInvalid
		}
		var c struct {
			response
			Authority string
			Nodes     []struct {
				activeRow
				Formal struct {
					ID   string
					Step string `json:"recommended_first_action"`
				}
			}
		}
		if err := query(&c, "--continuation", id); err != nil {
			return out, err
		}
		if !c.consistent(v.Context) || c.Schema != "pyramid-continuation-v1" || c.Authority != "reference_only" || len(c.Nodes) != 1 {
			return out, ErrChanged
		}
		row := c.Nodes[0]
		if row.Node != id || row.Execution != "paused" || row.Handoff != v.handoffs[id] || row.Formal.ID != row.Handoff {
			return out, ErrChanged
		}
		out.Step = caption(row.Formal.Step)
	case "node":
		out.Definition = node
		ids := v.proofIDs[id]
		if v.Lifecycle != "active" || len(ids) == 0 {
			return out, nil
		}
		var s struct {
			response
			Focus                   struct{ Target string }
			Execution, Verification string
			Evidence                []struct {
				Requirement, Action string
				Audited             []string `json:"audited_runs"`
			}
		}
		flags := []string{"--status", id}
		schema := "pyramid-node-status-v1"
		if len(ids) > 8 {
			flags = append(flags, "--full")
			schema = "pyramid-status-v1"
		}
		if err := query(&s, flags...); err != nil {
			return out, err
		}
		if s.Schema != schema || !s.consistent(v.Context) || s.Focus.Target != id ||
			len(ids) <= 8 && (s.Execution != node.Execution || s.Verification != node.Verification) {
			return out, ErrChanged
		}
		seen := map[int]bool{}
		for _, row := range s.Evidence {
			i := slices.Index(ids, row.Requirement)
			if i < 0 || seen[i] || !slices.Contains([]string{"blocked", "collect", "refresh", "reuse", "unknown"}, row.Action) {
				return out, ErrInvalid
			}
			seen[i] = true
			out.Proofs = append(out.Proofs, plan.Proof{Index: i, Action: row.Action, Audited: len(row.Audited)})
		}
	default:
		return out, ErrInvalid
	}
	return out, nil
}
