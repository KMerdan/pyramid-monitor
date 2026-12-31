package live

import (
	"strings"
	"testing"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

func TestMeasurementsDisplayOnly(t *testing.T) {
	v := pyramid.Snapshot{Panel: &plan.Details{}}
	if measurementDetails(v) != nil {
		t.Fatal("empty projection")
	}
	v.Measurements = []pyramid.Measurement{
		{RunID: "REF-F6025D22F7", Attempt: 1, Task: "TASK-1",
			Coverage: &pyramid.MeasurementCoverage{Files: 1, Scope: "changed", Base: strings.Repeat("a", 40), Covered: 1, Total: 2, Uncovered: []string{"a:2"}}},
		{RunID: "REF-BD205D22F7", Attempt: 3, Tests: &pyramid.MeasurementTests{Format: "junit", Passed: 1, Skipped: 1}},
	}
	v.TestHistory = []pyramid.TestRound{{Task: "TASK-1", Round: 1, Failed: 3}}
	got := measurementDetails(v)
	if len(got.Runs) != 2 || got.Runs[0].Tests != nil || got.Runs[0].Coverage.Base != strings.Repeat("a", 12) || got.Runs[1].Coverage != nil || got.Runs[1].Tests.Skipped != 1 || got.History[0].Failed != 3 || v.Panel.Measurements != nil {
		t.Fatal("mixed measurement types or mutated cached view")
	}
	v.Panel = nil
	if measurementDetails(v) != nil {
		t.Fatal("measurements without a panel")
	}
}
