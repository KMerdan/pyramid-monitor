package weekly

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/ingest"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func sampleReport(scope, run string, attempt uint64, at time.Time, pass, fail, skip uint64) pyramid.TestReport {
	return pyramid.TestReport{
		Schema: "monitor-observation-v1", WorktreeID: scope, Source: "pyramid.tests", Type: "pyramid.test.summary",
		ID: fmt.Sprintf("%s.%d", run, attempt), Time: at, ObservedAt: cutoff, Freshness: "current",
		Provenance: pyramid.Provenance{Adapter: "vitest", Basis: "measured"},
		Data:       pyramid.TestSummary{Run: run, Attempt: attempt, TestCounts: pyramid.TestCounts{Passed: pass, Failed: fail, Skipped: skip}},
	}
}

func TestImportedTestWindowsAndReplay(t *testing.T) {
	start, end, _ := window.Bounds()
	start, end = start.UTC(), end.UTC()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	first := sampleReport(project, a, 1, start, 1, 9, 1)
	retry := sampleReport(project, a, 3, start.Add(time.Hour), 14, 0, 0)
	other := sampleReport(project, b, 4, end.Add(-time.Nanosecond), 3, 0, 2)
	other.Provenance.Adapter = "junit"
	reports := []pyramid.TestReport{
		other, retry, first, retry,
		sampleReport(project, a, 5, end, 51, 0, 0),
		sampleReport(project, b, 1, start.Add(-time.Nanosecond), 1, 1, 1),
	}
	raw, err := json.Marshal(reports)
	if err != nil {
		t.Fatal(err)
	}
	p := load(t, strings.Replace(empty, "[]", string(raw), 1))
	early := analyze(t, p, start, window)
	expect(t, early, "events", 1)
	expect(t, early, "measured_qa.failed", 9)
	expect(t, early, "measured_qa.attempts", 1)
	s := analyze(t, p, cutoff, window)
	for k, n := range map[string]uint64{
		"events": 3, "window.empty": 0, "history.before_start": 1, "measured_qa.runs": 2,
		"measured_qa.attempts": 3, "measured_qa.passed": 17, "measured_qa.failed": 0, "measured_qa.skipped": 2,
	} {
		expect(t, s, k, n)
	}
	unavailable(t, s, "qa.attempts", "qa.passed", "current.coverage_bp", "current.proof", "usage.measured_tokens", "audit.passed")
	if _, ok := s.Metrics["core_qa.passed"]; ok {
		t.Fatal("independent measurements supplied a Core verdict")
	}
	next := service.Window{Start: window.End, End: "2026-03-16", TimeZone: window.TimeZone}
	nextWeek := analyze(t, p, cutoff, next)
	expect(t, nextWeek, "measured_qa.passed", 51)
	expect(t, nextWeek, "measured_qa.attempts", 1)
	later := analyze(t, p, cutoff.AddDate(0, 0, 15), service.Window{Start: next.End, End: "2026-03-23", TimeZone: window.TimeZone})
	expect(t, later, "window.empty", 1)
	if _, ok := later.Metrics["measured_qa.attempts"]; ok {
		t.Fatal("undocumented zero or report from another week")
	}

	var rendered bytes.Buffer
	if err := Write(&rendered, "both", window, s); err != nil || !strings.Contains(rendered.String(), "Runs 2, observed attempts 3, passed 17, failed 0, skipped 2") ||
		strings.Contains(rendered.String(), a) || strings.Contains(rendered.String(), project) {
		t.Fatal("unavailable or unredacted report", err)
	}
	delete(s.Metrics, "measured_qa.failed")
	if err := Write(&rendered, "both", window, s); err != ErrReport {
		t.Fatal("accepted incomplete optional group")
	}
}

func TestStoredReportsSurviveAReplacedPublication(t *testing.T) {
	ctx := t.Context()
	temp := func() string {
		d, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil || os.Chmod(d, 0700) != nil {
			t.Fatal("fixture")
		}
		return d
	}
	state, root := temp(), temp()
	open := func() *store.Store {
		db, err := store.Open(ctx, state)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	if err := os.Mkdir(filepath.Join(root, ".pyramid"), 0700); err != nil {
		t.Fatal(err)
	}
	db := open()
	reg, err := db.Register(ctx, store.Project{Root: root, Metadata: ".pyramid", Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	scope := reg.ID()
	at := cutoff.Add(-24 * time.Hour)
	core := pyramid.Observation{
		Schema: "monitor-observation-v1", WorktreeID: scope, Source: "pyramid.core", ID: "PRIVATE-evt", Type: "pyramid.coverage.collected",
		Time: at, ObservedAt: cutoff, Freshness: "current", Provenance: pyramid.Provenance{Adapter: "pyramid", Basis: "published"},
		Data:    pyramid.Evidence{Phase: "test"},
		Pyramid: pyramid.Context{PlanID: "PRIVATE-plan", PlanRevision: 1, GraphVersion: 1, ContextID: "CTX-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	}
	// The native observation may already exist from an older daemon.
	if err := ingest.Publication(ctx, reg, []pyramid.Observation{core}, nil); err != nil {
		t.Fatal(err)
	}
	gate := sampleReport(scope, pyramid.CoverageRun(scope, core.ID), 1, at, 11, 1, 2)
	gate.Provenance = core.Provenance
	run := sampleReport(scope, strings.Repeat("b", 64), 1, at, 14, 0, 0)
	save := func() {
		if err := ingest.TestReports(ctx, reg, []pyramid.TestReport{gate, run}); err != nil {
			t.Fatal(err)
		}
	}
	save()
	before, err := reg.Snapshot(ctx)
	if err != nil || before.Events != 3 {
		t.Fatal(before, err)
	}
	gate.ObservedAt = gate.ObservedAt.Add(time.Hour)
	save()
	bad := run
	bad.Data.Passed = 99
	if !errors.Is(ingest.TestReports(ctx, reg, []pyramid.TestReport{bad}), store.ErrBatch) {
		t.Fatal("accepted conflicting retry of the same occurrence")
	}
	if after, err := reg.Snapshot(ctx); err != nil || after != before {
		t.Fatal("replay or conflict mutated stored evidence")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open()
	defer db.Close()
	reg, err = db.Resume(ctx, scope, root)
	if err != nil {
		t.Fatal(err)
	}
	// The current report has since become stale. Only the durable history
	// remains and cannot supply a current gate or proof.
	if err := ingest.TestReports(ctx, reg, nil); err != nil {
		t.Fatal(err)
	}
	p, err := Read(ctx, reg, before.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	s := analyze(t, p, cutoff, window)
	expect(t, s, "events", 2)
	expect(t, s, "core_qa.attempts", 1)
	expect(t, s, "core_qa.passed", 11)
	expect(t, s, "core_qa.failed", 1)
	expect(t, s, "core_qa.skipped", 2)
	expect(t, s, "measured_qa.passed", 14)
	unavailable(t, s, "qa.passed", "current.coverage_bp", "current.proof", "current.released")
	var out bytes.Buffer
	if err := Write(&out, "both", window, s); err != nil || strings.Contains(out.String(), "PRIVATE") ||
		!strings.Contains(out.String(), "Attempts 1, passed 11, failed 1, skipped 2") || strings.Contains(out.String(), gate.Data.Run) {
		t.Fatal("lost or unredacted Core report")
	}
	p.Rows = p.Rows[1:]
	if _, err := p.Analyze(ctx, cutoff, window); err != ErrInput {
		t.Fatal("accepted unlinked Core supplement")
	}
}

func TestRejectInvalidTestReports(t *testing.T) {
	run := strings.Repeat("c", 64)
	at := cutoff.Add(-24 * time.Hour)
	raw, err := json.Marshal(sampleReport(project, run, 1, at, 14, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{"vitest", "pyramid"}, {"measured", "published"}, {"pyramid.tests", "codex"},
		{run + ".1", run + ".3"}, {`"attempt":1`, `"attempt":0`}, {`"passed":14`, `"passed":0`},
		{`"passed":14`, `"passed":1000000001`}, {`"failed":0,`, ""}, {`"skipped":0`, `"skipped":null`},
		{`"failed":0`, `"failed":0,"text":"PRIVATE"`}, {at.Format(time.RFC3339), cutoff.Add(time.Hour).Format(time.RFC3339)},
	} {
		edited := strings.Replace(string(raw), change[0], change[1], 1)
		body := strings.Replace(empty, "[]", "["+edited+"]", 1)
		if _, err := Decode(strings.NewReader(body), project); err != ErrInput || edited == string(raw) {
			t.Errorf("accepted malformed summary %v, %v", change, err)
		}
	}
}
