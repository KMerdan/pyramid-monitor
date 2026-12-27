package history

import (
	"slices"
	"strings"

	"github.com/KMerdan/pyramid-monitor/engine/usage"
)

// Copies can change a Codex session ID while preserving turn and event IDs.
// Keep the possible hook keys privately. Never guess which session owns a
// duplicated event when linking it to a workflow receipt.
func normalize(rows []usage.Evidence) View {
	v := View{aliases: map[string][]string{}}
	slices.SortFunc(rows, func(a, b usage.Evidence) int {
		if a.ID != b.ID {
			return strings.Compare(a.ID, b.ID)
		}
		if x := a.At.Compare(b.At); x != 0 {
			return x
		}
		return strings.Compare(a.TurnID, b.TurnID)
	})
	for len(rows) > 0 {
		r := rows[0]
		end := 1
		for end < len(rows) && rows[end].ID == r.ID {
			end++
		}
		group := rows[:end]
		rows = rows[end:]
		// Claude writes multiple content blocks with updated counters
		// for the same message. Only its final reading contributes.
		if r.Source == "claude" {
			r = group[len(group)-1]
		}
		conflict := false
		for _, other := range group {
			if r.Source == "claude" && other.At.Before(r.At) {
				continue
			}
			if other.TurnID != r.TurnID {
				v.aliases[r.TurnID] = append(v.aliases[r.TurnID], other.TurnID)
				r.SharedTurn = true
			}
			if other.Input != r.Input || other.Output != r.Output || other.CachedInput != r.CachedInput ||
				other.ReasoningOutput != r.ReasoningOutput || other.ModelKey != r.ModelKey || other.Model != r.Model || !other.At.Equal(r.At) {
				conflict = true
			}
		}
		if conflict {
			v.Partial = true
			continue
		}
		v.Rows = append(v.Rows, r)
	}
	return v
}

type totals struct {
	input, output, cached, reasoning int64
	missingCached, missingReasoning  bool
	model, key                       string
	mixed                            bool
}

func (t totals) add(e usage.Evidence) totals {
	if e.ModelKey != "" {
		if t.key != "" && t.key != e.ModelKey {
			t.mixed = true
		}
		t.model, t.key = e.Model, e.ModelKey
	}
	t.input += e.Input.Value
	t.output += e.Output.Value
	t.cached += e.CachedInput.Value
	t.reasoning += e.ReasoningOutput.Value
	t.missingCached = t.missingCached || !e.CachedInput.Known
	t.missingReasoning = t.missingReasoning || !e.ReasoningOutput.Known
	return t
}

func (t totals) conflicts(other totals) bool {
	return t.input != other.input || t.output != other.output ||
		!t.missingCached && !other.missingCached && t.cached != other.cached ||
		!t.missingReasoning && !other.missingReasoning && t.reasoning != other.reasoning
}

// Reconcile selects one source per overlapping Codex turn. The hook
// provides request identity, the transcript an independent control total.
// A disagreement leaves the hook subtotal visible but unassigned.
func (v View) Reconcile(hook []usage.Evidence) ([]usage.Evidence, bool) {
	out := slices.Clone(hook)
	partial := v.Partial
	seen := map[string]totals{}
	check := map[string]totals{}
	for _, e := range hook {
		if e.Source == "codex" && e.Kind == usage.Request {
			seen[e.TurnID] = seen[e.TurnID].add(e)
		}
	}
	for _, e := range v.Rows {
		key := e.TurnID
		if e.Source == "codex" {
			if _, ok := seen[key]; !ok {
				for _, alias := range v.aliases[key] {
					if _, ok := seen[alias]; ok {
						key = alias
						break
					}
				}
			}
			if _, ok := seen[key]; ok {
				check[key] = check[key].add(e)
				continue
			}
		}
		out = append(out, e)
	}
	for i := range out {
		e := &out[i]
		t, ok := check[e.TurnID]
		if !ok || e.Kind != usage.Request {
			continue
		}
		if t.conflicts(seen[e.TurnID]) || t.mixed || t.key != "" && e.ModelKey != "" && t.key != e.ModelKey {
			e.Disputed = true
			partial = true
		} else if t.key != "" {
			// A matching turn has exactly one recorded model. Keep its
			// comparison key when the request hook omits that field.
			e.ModelKey, e.Model = t.key, t.model
		}
	}
	return out, partial
}
