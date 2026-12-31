package pyramid

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

type TestCounts struct {
	Passed  uint64 `json:"passed"`
	Failed  uint64 `json:"failed"`
	Skipped uint64 `json:"skipped"`
}

type testEvidence struct {
	ref, reason string
	counts      TestCounts
}

// Decode only the counters in an already committed coverage event. Core
// computes its evidence reference over the complete canonical JSON object.
// A missing field or an encoding mismatch leaves counts unavailable.
func coverageTests(event []byte) *testEvidence {
	var e struct {
		Payload struct {
			Record json.RawMessage `json:"coverage_evidence"`
		}
	}
	if json.Unmarshal(event, &e) != nil {
		return nil
	}
	var record map[string]any
	dec := json.NewDecoder(bytes.NewReader(e.Payload.Record))
	dec.UseNumber()
	if dec.Decode(&record) != nil || record["schema"] != "pyramid-coverage-v1" {
		return nil
	}
	reason, ok := record["reason"].(string)
	if !ok {
		return nil
	}
	var test struct {
		Tests struct{ Passed, Failed, Skipped *uint64 }
	}
	if json.Unmarshal(e.Payload.Record, &test) != nil {
		return nil
	}
	counts := test.Tests
	for _, n := range []*uint64{counts.Passed, counts.Failed, counts.Skipped} {
		if n == nil || *n > 1<<40 {
			return nil
		}
	}
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if enc.Encode(record) != nil {
		return nil
	}
	sum := sha256.Sum256(bytes.TrimSuffix(raw.Bytes(), []byte{10}))
	return &testEvidence{fmt.Sprintf("sha256:%x", sum), reason, TestCounts{*counts.Passed, *counts.Failed, *counts.Skipped}}
}

func (v Snapshot) currentTests() *TestCounts {
	if e := v.testEvent(); e != nil {
		return &e.tests.counts
	}
	return nil
}

func (v Snapshot) testEvent() *Observation {
	if v.testRef == "" || v.Coverage == nil || v.Coverage.Required != "required" {
		return nil
	}
	switch v.Coverage.Reason {
	case "passed", "below_minimum", "no_applicable_lines", "tests_failed", "tests_skipped", "command_failed", "empty", "incomplete":
	default:
		return nil
	}
	for i := len(v.Observations) - 1; i >= 0; i-- {
		e := &v.Observations[i]
		if e.Type != "pyramid.coverage.collected" {
			continue
		}
		if e.tests != nil && e.tests.ref == v.testRef && e.tests.reason == v.Coverage.Reason {
			return e
		}
		return nil
	}
	return nil
}
