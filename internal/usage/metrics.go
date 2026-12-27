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
		"measured_tokens":  amount(s.Measured, s.Coverage == "partial" || s.Measured == nil && (reason != "incomplete" || s.Requests > 0), reason),
		"estimated_tokens": amount(s.Estimated, s.Missing["estimate"] > 0, "incomplete"),
		"document_tokens":  amount(s.DocumentTokens, s.Missing["document"] > 0, "incomplete"),
		"requests":         observed(s.Requests), "turns": observed(s.Turns),
		"retries":     amount(s.Retries, s.Missing["retry"] > 0, "incomplete"),
		"usage_tasks": observed(s.Tasks), "receipts": observed(s.Receipts),
		"unassigned_tokens": amount(r.ByPhase["unclassified"].Measured, false, ""),
	}
	for _, p := range []string{"plan", "execute", "test", "audit", "advise"} {
		b := r.ByPhase[p]
		out["measured_tokens."+p] = amount(b.Measured, b.Coverage == "partial" || b.Measured == nil && b.Requests > 0, "incomplete")
		out["estimated_tokens."+p] = amount(b.Estimated, b.Missing["estimate"] > 0, "incomplete")
	}
	return out
}
