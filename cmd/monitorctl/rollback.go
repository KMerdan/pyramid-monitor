package main

import (
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/KMerdan/pyramid-monitor/internal/service"
)

var incompatibleReader = errors.New("rollback blocked because the previous package could not verify Core test counts")

// One coverage event with its published test summary. The run is
// pyramid.CoverageRun("probe", "gate"). Keep this replay independent of
// the installed registry and of any changes to how new events are written.
const probeRun = "9c96c0c7c118e596aa2f814f63e4666cff87c32ed9f0196b783919a4fde9af26"
const rollbackInput = `{
  "schema":"monitor-weekly-input-v1","worktree_id":"probe","observations":[
    {"schema":"monitor-observation-v1","worktree_id":"probe",
     "time":"2026-01-01T00:00:00Z","observed_at":"2026-01-01T00:00:00Z","freshness":"current",
     "provenance":{"adapter":"pyramid","basis":"published"},
     "source":"pyramid.core","id":"gate","type":"pyramid.coverage.collected","data":{"phase":"test"},
     "pyramid":{"plan_id":"plan","plan_revision":1,"graph_version":1,"context_id":"CTX-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}},
    {"schema":"monitor-observation-v1","worktree_id":"probe",
     "time":"2026-01-01T00:00:00Z","observed_at":"2026-01-01T00:00:00Z","freshness":"current",
     "provenance":{"adapter":"pyramid","basis":"published"},
     "source":"pyramid.tests","id":"` + probeRun + `.1","type":"pyramid.test.summary",
     "data":{"run":"` + probeRun + `","attempt":1,"passed":7,"failed":2,"skipped":1}}
  ]
}`

// Older readers also speak protocol 1.0 but count the supplement as a
// second event. Check before stopping a running job or switching a stopped one.
func verifyRollback(dir, version string) error {
	if err := verify(dir, version); err != nil {
		return err
	}
	out, err := probe(filepath.Join(dir, "monitor"), rollbackInput, "report", "-input", "-",
		"-worktree", "probe", "-zone", "UTC", "-start", "2026-01-01", "-as-of", "2026-01-08T00:00:00Z")
	var report struct {
		Schema  string
		Metrics map[string]service.Metric
	}
	if err != nil || json.Unmarshal(out, &report) != nil || report.Schema != "monitor-weekly-report-v1" {
		return incompatibleReader
	}
	for name, want := range map[string]uint64{
		"events": 1, "core_qa.attempts": 1, "core_qa.passed": 7, "core_qa.failed": 2, "core_qa.skipped": 1,
	} {
		got := report.Metrics[name]
		if got.State != "known" || got.Reason != "" || got.Value == nil || *got.Value != want {
			return incompatibleReader
		}
	}
	return nil
}
