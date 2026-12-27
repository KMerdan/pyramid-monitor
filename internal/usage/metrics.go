package usage

import ledger "github.com/KMerdan/pyramid-monitor/engine/usage"

// Metric mirrors a v1 quantity. Unavailable values serialize as null.
type Metric struct {
	State  string  `json:"state"`
	Value  *uint64 `json:"value"`
	Reason string  `json:"reason,omitempty"`
}

func amount(value *int64, partial bool, reason string) Metric {
	if value == nil {
		if !partial {
			reason = "no_evidence"
		}
		return Metric{State: "unavailable", Reason: reason}
	}
	n := uint64(*value)
	if partial {
		return Metric{State: "partial", Value: &n, Reason: reason}
	}
	return Metric{State: "known", Value: &n}
}

func observed(n int64) Metric {
	if n == 0 {
		return amount(nil, false, "")
	}
	return amount(&n, false, "")
}

func measured(s ledger.Summary, reason string) Metric {
	partial := s.Coverage == "partial" || s.Measured == nil && (reason != "incomplete" || s.Requests > 0)
	return amount(s.Measured, partial, reason)
}

// Metrics projects a fixed set of names. No caller-controlled keys, session
// labels, event IDs or plan details enter a client frame.
func Metrics(r ledger.Report) map[string]Metric {
	s := r.Total
	reason := "incomplete"
	if r.Excluded["conflicting_replay"] > 0 || r.Excluded["turn_conflict"] > 0 ||
		r.Unassigned["turn_conflict"].Requests > 0 || r.Unassigned["identity_conflict"].Requests > 0 {
		reason = "conflict"
	} else if r.Unassigned["shared_turn"].Requests > 0 || r.Unassigned["ambiguous_attempt"].Requests > 0 {
		reason = "ambiguous"
	}
	out := map[string]Metric{
		"measured_tokens":   measured(s, reason),
		"estimated_tokens":  amount(s.Estimated, s.Missing["estimate"] > 0, "incomplete"),
		"document_tokens":   amount(s.DocumentTokens, s.Missing["document"] > 0, "incomplete"),
		"requests":          observed(s.Requests),
		"turns":             observed(s.Turns),
		"retries":           amount(s.Retries, s.Missing["retry"] > 0, "incomplete"),
		"usage_tasks":       observed(s.Tasks),
		"receipts":          observed(s.Receipts),
		"unassigned_tokens": measured(r.ByPhase["unclassified"], reason),
	}
	// Optional subsets of unassigned_tokens. Only the local host deltas
	// contribute, even when a different plan claims the turn.
	for _, name := range []string{"shared_turn", "foreign_plan"} {
		b := r.Unassigned[name]
		if b.Measured != nil && *b.Measured >= 0 && *b.Measured <= 1<<53-1 {
			out["unassigned_tokens."+name] = measured(b, "ambiguous")
		}
	}
	series := func(name string, b ledger.Summary) {
		out["measured_tokens."+name] = measured(b, "incomplete")
		out["estimated_tokens."+name] = amount(b.Estimated, b.Missing["estimate"] > 0, "incomplete")
	}
	for _, p := range []string{"plan", "execute", "test", "audit", "advise"} {
		series(p, r.ByPhase[p])
	}
	for _, role := range []string{"plan", "execute", "check", "advise"} {
		series("role."+role, r.ByRole[role])
	}
	return out
}

// ObservedMetrics extends the fixed v1 keys for online publications. A
// missing measurement cannot establish a zero. With measured evidence,
// the partition describes only the observed subtotal, even when partial.
func ObservedMetrics(r ledger.Report) map[string]Metric {
	out := Metrics(r)
	t := r.Total
	if t.Measured == nil {
		return out
	}
	var unassigned int64
	if n := r.ByPhase["unclassified"].Measured; n != nil {
		unassigned = *n
	}
	linked := *t.Measured - unassigned
	partial := t.Coverage == "partial"
	out["pyramid_tokens"] = amount(&linked, partial, "incomplete")
	if out["unassigned_tokens"].Value == nil {
		out["unassigned_tokens"] = amount(&unassigned, partial, "incomplete")
	}
	out["input_tokens"] = amount(t.Input, t.Missing["input"] > 0, "incomplete")
	out["output_tokens"] = amount(t.Output, t.Missing["output"] > 0, "incomplete")
	out["cached_input_tokens"] = amount(t.CachedInput, t.Missing["cached_input"] > 0, "incomplete")
	out["reasoning_output_tokens"] = amount(t.ReasoningOutput, t.Missing["reasoning_output"] > 0, "incomplete")
	for _, provider := range []string{"codex", "claude", "opencode"} {
		if b := r.BySource[provider]; b.Measured != nil {
			out["provider."+provider] = measured(b, "incomplete")
		}
	}
	for model, b := range r.ByModel {
		if b.Measured != nil && ledger.ModelGroup(model) == model {
			out["model."+model] = measured(b, "incomplete")
		}
	}
	return out
}
