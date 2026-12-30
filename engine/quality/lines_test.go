package quality

import (
	"testing"
)

// The gate, the measured numbers and the recorded audit answer different
// questions. Each row lists them side by side for one word of the runtime.
func TestLineCoverageFactsStayApart(t *testing.T) {
	base := candidate()
	base.Evidence = nil
	for _, test := range []struct {
		reason   string
		measured *Fraction
		gate     string
		bp       any // basis points or the reason why there are none
		audit    string
	}{
		{"passed", &Fraction{90, 100}, "passed", 9000, "fail"},
		{"below_minimum", &Fraction{89, 100}, "failed", 8900, "pass"},
		{"no_applicable_lines", &Fraction{0, 0}, "not_applicable", "no_evidence", ""},
		{"stale", nil, "stale", "incomplete", "pass"},
		{"missing", nil, "unconfirmed", "no_evidence", "fail"},
		{"policy_mismatch", nil, "unconfirmed", "conflict", ""},
		{"command_failed", nil, "unconfirmed", "incomplete", "pass"},
		{"tests_failed", nil, "unconfirmed", "incomplete", "pass"},
		{"tests_skipped", nil, "unconfirmed", "incomplete", "pass"},
		{"incomplete", nil, "unconfirmed", "incomplete", "pass"},
		{"empty", nil, "unconfirmed", "incomplete", "pass"},
		{"invalid", nil, "unconfirmed", "incomplete", "pass"},
		{"baseline_unavailable", nil, "unconfirmed", "incomplete", ""},
		{"quarantined", nil, "unconfirmed", "unsupported", "unknown"},
	} {
		c := base
		c.Lines = &Lines{Required: "required", Minimum: 90, Reason: test.reason, Measured: test.measured, Audit: test.audit}
		r := analyze(t, c, nil)
		if r.CoverageGate != test.gate {
			t.Errorf("%s: gate %s", test.reason, r.CoverageGate)
		}
		want(t, r, map[string]uint64{"coverage_required": 1, "threshold_bp": 9000})
		names := []string{"coverage_bp", "covered_lines", "total_lines"}
		if n, ok := test.bp.(int); ok {
			want(t, r, map[string]uint64{"coverage_bp": uint64(n), "covered_lines": test.measured.Part, "total_lines": test.measured.Total})
		} else {
			if test.measured != nil {
				want(t, r, map[string]uint64{"covered_lines": 0, "total_lines": 0})
				names = names[:1]
			}
			unknowns(t, r, names...)
			for _, name := range names {
				if r.Metrics[name].Reason != test.bp {
					t.Errorf("%s: %s %+v", test.reason, name, r.Metrics[name])
				}
			}
		}
		switch test.audit {
		case "pass":
			want(t, r, map[string]uint64{"coverage_audit": 1})
		case "fail":
			want(t, r, map[string]uint64{"coverage_audit": 0})
		default:
			unknowns(t, r, "coverage_audit")
		}
		// Measuring approves nothing and names no revision.
		unknowns(t, r, "current_proof", "linked_revision", "released")
		if r.LinkedCommit != "" {
			t.Error("linked a commit")
		}
	}
}

func TestCoverageThatDoesNotApply(t *testing.T) {
	c := candidate()
	c.Evidence = nil
	c.Lines = &Lines{Required: "off", Reason: "off"}
	r := analyze(t, c, nil)
	want(t, r, map[string]uint64{"coverage_required": 0})
	unknowns(t, r, "coverage_bp", "threshold_bp", "covered_lines", "total_lines", "coverage_audit")
	if r.CoverageGate != "disabled" {
		t.Fatal(r.CoverageGate)
	}
	// Nobody decided anything. That is not an opt-out.
	c.Lines = &Lines{Required: "unspecified", Reason: "unspecified"}
	r = analyze(t, c, nil)
	unknowns(t, r, "coverage_required", "coverage_bp", "threshold_bp")
	if r.CoverageGate != "unconfirmed" {
		t.Fatal(r.CoverageGate)
	}
	// A runtime that cannot answer leaves every one of these open, and the
	// one that older reports carry keeps its reason.
	c.Lines, c.Proofs = nil, nil
	r = analyze(t, c, nil)
	for _, name := range []string{"coverage_required", "coverage_audit", "threshold_bp", "covered_lines", "total_lines", "evidence_bp", "proofs_current", "proofs_stale", "proofs_missing"} {
		if m := r.Metrics[name]; m.State != "unavailable" || m.Reason != "unsupported" || m.Value != nil {
			t.Errorf("%s %+v", name, m)
		}
	}
	if r.CoverageGate != "unconfirmed" || r.Metrics["coverage_bp"].Reason != "not_collected" {
		t.Fatal("changed an earlier answer", r.CoverageGate, r.Metrics["coverage_bp"])
	}
}

func TestContradictoryCoverageIsRefused(t *testing.T) {
	for name, bad := range map[string]Lines{
		"requirement":    {Required: "maybe", Reason: "passed"},
		"audit":          {Required: "required", Reason: "missing", Audit: "waived"},
		"minimum":        {Required: "required", Minimum: 101, Reason: "missing"},
		"above total":    {Required: "required", Minimum: 90, Reason: "passed", Measured: &Fraction{101, 100}},
		"unmeasured":     {Required: "required", Minimum: 90, Reason: "tests_failed", Measured: &Fraction{90, 100}},
		"stale numbers":  {Required: "required", Minimum: 90, Reason: "stale", Measured: &Fraction{90, 100}},
		"not applicable": {Required: "off", Reason: "passed", Measured: &Fraction{90, 100}},
	} {
		c := candidate()
		c.Lines = &bad
		if _, err := Analyze(c, nil); err != ErrInput {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestProofCounts(t *testing.T) {
	c := candidate()
	c.Evidence = nil
	c.Proofs = &Proofs{Current: 2, Stale: 2, Missing: 4}
	r := analyze(t, c, nil)
	want(t, r, map[string]uint64{"proofs_current": 2, "proofs_stale": 2, "proofs_missing": 4, "evidence_bp": 2500})
	unknowns(t, r, "current_proof")
	// With rows left out these are lower bounds, and a share is not known.
	c.Proofs = &Proofs{Current: 16, Unlisted: true}
	r = analyze(t, c, nil)
	if m := r.Metrics["proofs_current"]; m.State != "partial" || m.Reason != "incomplete" || *m.Value != 16 {
		t.Fatalf("%+v", m)
	}
	unknowns(t, r, "proofs_stale", "proofs_missing", "evidence_bp")
	c.Proofs = &Proofs{}
	r = analyze(t, c, nil)
	want(t, r, map[string]uint64{"proofs_current": 0, "proofs_missing": 0})
	unknowns(t, r, "evidence_bp")
	c.Proofs = &Proofs{Current: 1 << 63}
	if _, err := Analyze(c, nil); err != ErrInput {
		t.Fatal(err)
	}
	c.Proofs, c.Blocked = nil, nil
	unknowns(t, analyze(t, c, nil), "blocked")
}
