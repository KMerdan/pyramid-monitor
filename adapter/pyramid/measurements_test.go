package pyramid

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

func saveProof(t *testing.T, root, text string) string {
	t.Helper()
	sha := fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
	write(t, filepath.Join(root, proofDir, sha), text)
	return fmt.Sprintf(`{"path":%q,"sha256":%q}`, proofDir+sha, sha)
}

func agentResult(task string, artifacts ...string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"schema":"agent-result-v1","task":%q,"outcome":"implemented",
    "proofs":[{"run":{"observations":[{"summary":"PRIVATE", "artifacts":[%s]}]}}]}`, task, strings.Join(artifacts, ",")))
}

func reportFor(commit string) string {
	return fmt.Sprintf(`{"schema":"pyramid-measurements-v1","plan_id":"PLAN-001","revision":2,"graph_version":3,"context_id":"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB",
    "commit":%q,"runs":[
    {"run_id":"PRIVATE-build","attempt":2,"completed_at":"2026-12-26T00:00:01Z","task":"A",
     "tests":{"format":"vitest","passed":4,"failed":0,"skipped":1},
     "coverage":{"format":"lcov","scope":"changed","files":1,"base":%q,"covered":0,"total":2,"uncovered":["src/模块.ts:2"]}},
    {"run_id":"TASK-1","attempt":1,"completed_at":"2026-12-25T00:00:01Z",
     "tests":{"format":"junit","passed":0,"failed":1,"skipped":0},
     "coverage":{"format":"lcov","scope":"project","files":1,"covered":0,"total":0,"uncovered":[]}}]}`, commit, strings.Repeat("f", 40))
}

func TestMeasurementsReadWithoutGate(t *testing.T) {
	cfg := disposable(t)
	cfg.Panel = true
	log := synthetic(t, cfg)
	log.respond = func(name string) string {
		return strings.Replace(replay(name), `"passed_gates":99`, `"primary":3,"executable":3,"implemented":1,"verified":1,"gates":1,"passed_gates":1`, 1)
	}
	dir := filepath.Join(cfg.Root, ".pyramid")
	write(t, filepath.Join(dir, "plan.json"), `{"plan_id":"PLAN-001","revision":2,"title":"Review","nodes":[
    {"id":"A","selection":"primary","kind":"implementation","title":"A"},
    {"id":"B","selection":"primary","kind":"research","title":"B"},
    {"id":"GATE-1","selection":"primary","kind":"audit","title":"Gate"}]}`)
	log1 := saveProof(t, cfg.Root, "PRIVATE\n Tests  1 failed | 2 passed (3)\nTests  24 passed (24)\nTests  24 passed (24)\n")
	log2 := saveProof(t, cfg.Root, "  \x1b[32mTests\x1b[0m    1 passed | 4 skipped (5)\r\n")
	saveProof(t, cfg.Root, "Tests  999 passed (999)\n") // no reference
	write(t, filepath.Join(dir, "state.json"), fmt.Sprintf(`{"context_id":"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB","graph_version":3,"nodes":{
       "A":{"execution":"implemented","verification":"pending","last_result":%s},
       "B":{"execution":"planned","verification":"unverified","last_result":null},
       "GATE-1":{"execution":"planned","verification":"passed"}}}`, agentResult("A", log1, log1, log2)))
	reader := log.reader()
	before := log.poll(reader, 5)
	ref := plan.Reference(cfg.WorktreeID, "A")
	want := []TestRound{{ref, 1, 2, 1, 0}, {ref, 2, 24, 0, 0}, {ref, 3, 24, 0, 0}, {ref, 4, 1, 0, 4}}
	if before.Panel == nil || before.MeasurementIssue != "" || before.TestHistoryPartial ||
		!slices.Equal(before.TestHistory, want) || len(before.Measurements) != 0 || before.Tests != nil {
		t.Fatalf("unexpected history or invented current tests: %v %v", before.TestHistory, before.MeasurementIssue)
	}
	file := filepath.Join(dir, "local-v1", "measurements.json")
	write(t, file, reportFor(before.Revision.Commit))
	after := log.poll(reader, 5)
	if len(after.Measurements) != 2 || after.Tests != nil || after.Coverage != nil ||
		after.Current.ClosureReady || !slices.Equal(after.TestHistory, want) {
		t.Fatalf("advisory report affected native results or disappeared: %v", after.MeasurementIssue)
	}
	current, older := after.Measurements[0], after.Measurements[1]
	if current.RunID != plan.Reference(cfg.WorktreeID, "run:PRIVATE-build") || current.Task != ref ||
		current.Attempt != 2 || *current.Tests != (MeasurementTests{"vitest", 4, 0, 1}) ||
		current.Coverage.Total != 2 || current.Coverage.Covered != 0 ||
		!slices.Equal(current.Coverage.Uncovered, []string{"src/模块.ts:2"}) ||
		older.Task != "" || older.RunID == "TASK-1" || older.Tests.Failed != 1 || older.Coverage.Total != 0 {
		t.Fatal("measurement selection, projection or values")
	}
	reports := after.TestReports(fixedClock)
	if len(reports) != 2 || reports[0].Data.Attempt != 2 || reports[0].Data.Passed != 4 ||
		reports[0].Time.Format("2006-01-02T15:04:05Z") != current.CompletedAt || reports[1].Data.Failed != 1 ||
		reports[0].Provenance != (Provenance{"vitest", "measured"}) || reports[1].Provenance != (Provenance{"junit", "measured"}) ||
		reports[0].Data.Run == reports[1].Data.Run || len(reports[0].Data.Run) != 64 || len(before.TestReports(fixedClock)) != 0 {
		t.Fatal("expected exactly the two dated imports, without log rounds")
	}
	saved, err := json.Marshal(reports)
	must(t, err)
	for _, s := range []string{"PRIVATE", "TASK-1", "PLAN-", "CTX-", current.RunID, ref, "模块", before.Revision.Commit, "coverage"} {
		if strings.Contains(string(saved), s) {
			t.Fatalf("private test report retained %q", s)
		}
	}
	wire, err := json.Marshal(after)
	must(t, err)
	for _, s := range []string{"vitest", "模块", "PRIVATE", "TestHistory", "Measurements", "proof-artifacts"} {
		if strings.Contains(string(wire), s) {
			t.Fatalf("snapshot exposes %q", s)
		}
	}
	gitSetup(t, cfg.Root, "commit", "--allow-empty", "-qm", "unrelated change")
	stale := log.poll(reader, 5)
	if stale.MeasurementIssue != "stale" || len(stale.Measurements) != 0 || len(stale.TestReports(fixedClock)) != 0 || !slices.Equal(stale.TestHistory, want) {
		t.Fatal("a new commit must invalidate the imported report and retain proof history")
	}
	log.cfg.Panel = false
	off := log.poll(log.reader(), 5)
	if off.MeasurementIssue != "" || len(off.TestHistory) != 0 {
		t.Fatal("sidebar-only projection read when disabled")
	}
}

func TestMeasurementsRejectMalformedAndStale(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	r := Reader{config: Config{Root: root}}
	file := filepath.Join(root, ".pyramid/local-v1/measurements.json")
	v := Snapshot{WorktreeID: "scope", Context: Context{"PLAN-001", 2, 3, "CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"}, Revision: GitRevision{Commit: strings.Repeat("a", 40)}, names: map[string]string{plan.Reference("scope", "A"): "A"}}
	body := reportFor(v.Revision.Commit)
	for _, tc := range []struct{ before, after, issue string }{
		{`"revision":2`, `"revision":1`, "stale"},
		{`"graph_version":3`, `"graph_version":4`, "stale"},
		{"PLAN-001", "PLAN-002", "stale"},
		{"pyramid-measurements-v1", "unknown", "invalid"},
		{"PRIVATE-build", "TASK-1", "invalid"},
		{"PRIVATE-build", "../bad", "invalid"},
		{`"attempt":2`, `"attempt":0`, "invalid"},
		{`"task":"A"`, `"task":"B"`, "invalid"},
		{"2026-12-26", "2026-12-29", "invalid"},
		{"2026-12-25", "2026-12-27", "invalid"},
		{"00:01Z", "00:01+00:00", "invalid"},
		{`"failed":0,`, "", "invalid"},
		{`"failed":0`, `"failed":null`, "invalid"},
		{`"failed":0`, `"failed":0,"Failed":0`, "invalid"},
		{`"failed":0`, `"failed":0,"path":"PRIVATE"`, "invalid"},
		{`"failed":1`, `"failed":0`, "invalid"},
		{"vitest", "other", "invalid"},
		{`"passed":4`, `"passed":-1`, "invalid"},
		{`"passed":4`, `"passed":1000000001`, "invalid"},
		{`"total":2`, `"total":0`, "invalid"},
		{`"covered":0`, `"covered":3`, "invalid"},
		{"changed", "project", "invalid"},
		{strings.Repeat("f", 40), "main", "invalid"},
		{"src/模块.ts:2", "/home/file:1", "invalid"},
		{"src/模块.ts:2", "src/../.env:1", "invalid"},
		{"src/模块.ts:2", "src/.git/config:1", "invalid"},
		{"src/模块.ts:2", "src/file:0", "invalid"},
		{"src/模块.ts:2", "src/file:01", "invalid"},
		{"src/模块.ts:2", "src/file:", "invalid"},
		{"src/模块.ts:2", `src/\u202efile:5`, "invalid"},
		{`"context_id":"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB",`, "", "stale"},
		{"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB", "CTX-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "stale"},
		{`"files":1`, `"files":0`, "invalid"},
		{`"uncovered":[]`, `"uncovered":null`, "invalid"},
	} {
		edited := strings.Replace(body, tc.before, tc.after, 1)
		write(t, file, edited)
		if rows, issue := r.measurements(&v, fixedClock); edited == body || len(rows) != 0 || issue != tc.issue {
			t.Errorf("replace %q with %q: issue %q, wanted %q", tc.before, tc.after, issue, tc.issue)
		}
	}
	write(t, file, body+strings.Repeat(" ", 256<<10))
	if _, issue := r.measurements(&v, fixedClock); issue != "invalid" {
		t.Fatal("oversized report accepted")
	}
	must(t, os.Remove(file))
	write(t, filepath.Join(root, "outside"), body)
	must(t, os.Symlink(filepath.Join(root, "outside"), file))
	if _, issue := r.measurements(&v, fixedClock); issue != "invalid" {
		t.Fatal("redirected report accepted")
	}
}
