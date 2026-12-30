package quality

// lines reports the gate, the measurement and the audit side by side. Only a
// completed measurement below the minimum is a failure. A broken or missing
// one leaves the gate open, whatever numbers came with it.
func (r *Report) lines(c *Lines, ref Reference) error {
	m := r.Metrics
	status := []Reference{ref}
	if c == nil {
		// coverage_bp keeps the reason that earlier reports recorded.
		for _, name := range []string{"coverage_required", "coverage_audit", "threshold_bp", "covered_lines", "total_lines"} {
			m[name] = unknown("unsupported", ref)
		}
		return nil
	}
	required := map[string]Metric{"required": count(1, status), "off": count(0, status), "unspecified": unknown("no_evidence", ref)}
	audit := map[string]Metric{"pass": count(1, status), "fail": count(0, status), "": unknown("no_evidence", ref), "unknown": unknown("unsupported", ref)}
	var ok bool
	if m["coverage_required"], ok = required[c.Required]; !ok {
		return ErrInput
	}
	if m["coverage_audit"], ok = audit[c.Audit]; !ok {
		return ErrInput
	}
	m["threshold_bp"] = unknown("no_evidence", ref)
	if c.Minimum > 100 {
		return ErrInput
	}
	if c.Minimum > 0 {
		m["threshold_bp"] = count(c.Minimum*100, status)
	}
	missing := "incomplete"
	switch c.Reason {
	case "passed":
		r.CoverageGate = "passed"
	case "no_applicable_lines":
		r.CoverageGate = "not_applicable"
	case "below_minimum":
		r.CoverageGate = "failed"
	case "stale":
		r.CoverageGate = "stale"
	case "off":
		r.CoverageGate, missing = "disabled", "no_evidence"
	case "missing", "unspecified":
		missing = "no_evidence"
	case "policy_mismatch":
		missing = "conflict"
	case "command_failed", "tests_failed", "tests_skipped", "incomplete", "empty", "invalid", "baseline_unavailable":
	default:
		missing = "unsupported"
	}
	if f := c.Measured; f != nil {
		if !valid(*f) || c.Required != "required" || r.CoverageGate != "passed" && r.CoverageGate != "failed" && r.CoverageGate != "not_applicable" {
			return ErrInput
		}
		m["covered_lines"], m["total_lines"], m["coverage_bp"] = count(f.Part, status), count(f.Total, status), ratio(*f, status)
		return nil
	}
	for _, name := range []string{"coverage_bp", "covered_lines", "total_lines"} {
		m[name] = unknown(missing, ref)
	}
	return nil
}

func (r *Report) proofs(c *Proofs, ref Reference) error {
	m := r.Metrics
	names := []string{"proofs_current", "proofs_stale", "proofs_missing"}
	if c == nil {
		for _, name := range append(names, "evidence_bp") {
			m[name] = unknown("unsupported", ref)
		}
		return nil
	}
	total := Fraction{c.Current, c.Current + c.Stale + c.Missing}
	if c.Stale > maxCount || c.Missing > maxCount || !valid(total) {
		return ErrInput
	}
	status := []Reference{ref}
	for i, n := range []uint64{c.Current, c.Stale, c.Missing} {
		m[names[i]] = count(n, status)
		if c.Unlisted {
			m[names[i]] = unknown("incomplete", ref)
			if n > 0 {
				m[names[i]] = Metric{State: "partial", Reason: "incomplete", Value: ptr(n), Samples: 1, References: status}
			}
		}
	}
	m["evidence_bp"] = ratio(total, status)
	if c.Unlisted {
		m["evidence_bp"] = unknown("incomplete", ref)
	}
	return nil
}
