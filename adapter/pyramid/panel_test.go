package pyramid

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

func TestPanelReadsOnlyDisplayFields(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".pyramid")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("plan", `{"plan_id":"P","revision":2,"title":"Review","nodes":[
 {"id":"PRIVATE-NAME","title":"<Task>","kind":"implementation","selection":"primary","acceptance_criteria":[{"description":"complete"}],
 "required_evidence":[{"id":"PRIV-REQ","description":"output","command":"secret"}],"agent":{"commands":["secret"],"allowed_write_scope":["src/a"," /secret","../secret","C:/secret"]}},
 {"id":"GATE-1","title":"Gate","kind":"audit","selection":"primary"},
 {"id":"hidden","title":"secret","selection":"alternative"}],"edges":[
 {"from":"GATE-1","to":"PRIVATE-NAME","type":"validation-requires"},
 {"from":"GATE-1","to":"hidden","type":"requires"}]}`)
	write("state", `{"context_id":"C","graph_version":3,"nodes":{
 "PRIVATE-NAME":{"execution":"implemented","verification":"pending","owner":"secret"},
 "GATE-1":{"execution":"planned","verification":"unverified"}}}`)
	v := Snapshot{Context: Context{"P", 2, 3, "C"}, WorktreeID: "scope", Progress: &Progress{Primary: 2, Executable: 2, Gates: 1, Implemented: 1}}
	r := Reader{config: Config{Root: root, Panel: true}}
	if err := r.criteria(&v); err != nil || v.Panel == nil {
		t.Fatal("missing panel", err)
	}
	v.completePanel()
	raw, _ := json.Marshal(v.Panel)
	if strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "PRIV-REQ") {
		t.Fatal(string(raw))
	}
	task := v.Panel.Nodes[0]
	if len(v.Panel.Nodes) != 2 || !slices.Equal(v.Panel.Nodes[1].Requires, []string{task.ID}) || !slices.Equal(task.Scopes, []string{"src/a"}) || v.Progress.WithCriteria != 1 {
		t.Fatal(string(raw))
	}
	v.Lifecycle = "active"
	calls := 0
	query := func(dst any, args ...string) error {
		calls++
		if !slices.Equal(args, []string{"--status", "PRIVATE-NAME"}) {
			t.Fatal(args)
		}
		return json.Unmarshal([]byte(`{"context":{"plan_id":"P","plan_revision":2,"graph_version":3,"id":"C"},"schema":"pyramid-node-status-v1","focus":{"target":"PRIVATE-NAME"},"execution":"implemented","verification":"pending","evidence":[{"requirement":"PRIV-REQ","action":"reuse","audited_runs":["secret"]}]}`), dst)
	}
	if _, err := v.selectPanel("node:PRIVATE-NAME", query); err == nil || calls != 0 {
		t.Fatal("accepted raw selection")
	}
	view, err := v.selectPanel("node:"+task.ID, query)
	if err != nil || calls != 1 || !slices.Equal(view.Proofs, []plan.Proof{{Index: 0, Action: "reuse", Audited: 1}}) {
		t.Fatal(err)
	}
	v.Context.GraphVersion++
	if _, err := v.selectPanel("node:"+task.ID, query); err != ErrChanged {
		t.Fatal("older answer accepted")
	}
}

func TestEventsStayBoundedAndAttributed(t *testing.T) {
	v := Snapshot{Panel: &plan.Details{Nodes: []plan.Node{{ID: "a"}}}, WorktreeID: "scope"}
	for i := 0; i < 600; i++ {
		v.Observations = append(v.Observations, Observation{Type: "pyramid.task.taken", Time: time.Unix(int64(i), 0), Data: Evidence{Subject: "a"}})
	}
	v.completePanel()
	if len(v.Panel.Events) != 512 || v.Panel.Omitted != 88 || v.Panel.Events[0].Node != v.Panel.Nodes[0].ID || v.Panel.Events[0].At.Unix() != 88 {
		t.Fatal("incorrect history window")
	}
}
func TestOnlyCurrentCoverageReportSuppliesTestCounts(t *testing.T) {
	const event = `{"payload":{"coverage_evidence":{"schema":"pyramid-coverage-v1","reason":"tests_failed","tests":{"skipped":1,"failed":2,"passed":17}}}}`
	e := coverageTests([]byte(event))
	if e == nil || e.ref != "sha256:81ec9e9fd76cdb05950d7d35efd53f482d01d733033b0148b138740a47b4a570" {
		t.Fatal("mismatched canonical reference", fmt.Sprint(e))
	}
	v := Snapshot{Coverage: &Coverage{Required: "required", Reason: "tests_failed"}, testRef: e.ref, Observations: []Observation{{Type: "pyramid.coverage.collected", tests: e}}}
	if got := v.currentTests(); got == nil || *got != (TestCounts{17, 2, 1}) {
		t.Fatal(got)
	}
	v.WorktreeID = "scope"
	v.Observations[0].ID = "event"
	v.Observations[0].Time = fixedClock.Add(-time.Hour)
	reports := v.TestReports(fixedClock)
	if len(reports) != 1 || reports[0].Time != v.Observations[0].Time || reports[0].Provenance != (Provenance{"pyramid", "published"}) ||
		reports[0].Data != (TestSummary{CoverageRun("scope", "event"), 1, TestCounts{17, 2, 1}}) {
		t.Fatal("lost the source publication or its timestamp")
	}
	v.Coverage.Reason = "stale"
	if v.currentTests() != nil || len(v.TestReports(fixedClock)) != 0 {
		t.Fatal("stale tests")
	}
	v.Coverage.Reason = e.reason
	v.testRef = "other"
	if v.currentTests() != nil {
		t.Fatal("unmatched report")
	}
	v.testRef = e.ref
	v.Observations = append(v.Observations, Observation{Type: "pyramid.coverage.collected"})
	if v.currentTests() != nil {
		t.Fatal("reused older report")
	}
}

func TestFallbackCoverageTestCounts(t *testing.T) {
	cfg := disposable(t)
	cfg.Panel = true
	log := synthetic53s(t, cfg)
	write(t, filepath.Join(cfg.Root, ".pyramid/events/ev3.json"), `{
 "schema":"pyramid-event-v1","id":"ev3","type":"coverage.collected","at":"2026-12-23T00:00:00Z",
 "plan_id":"PLAN-001","plan_revision":2,"graph_version":3,"context_id":"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB",
 "payload":{"coverage_evidence":{"schema":"pyramid-coverage-v1","reason":"tests_failed","tests":{"skipped":1,"failed":2,"passed":17}}}}`)
	const ref = "sha256:81ec9e9fd76cdb05950d7d35efd53f482d01d733033b0148b138740a47b4a570"
	for _, tc := range []struct {
		reason, ref string
		want        bool
	}{
		{"tests_failed", ref, true},
		{"stale", ref, false},
		{"tests_failed", "sha256:" + strings.Repeat("0", 64), false},
	} {
		log.respond = func(name string) string {
			switch name {
			case atomic:
				return exit2 + `{"schema":"pyramid-snapshot-v1","state":"unsupported","reason":"size","capabilities":{"snapshot":true}}`
			case "inspect --status --full":
				coverage := fmt.Sprintf(`"line_coverage":{"schema":"pyramid-coverage-status-v1","applicability":"required",
 "scope":"project","minimum":90,"current":{"valid":false,"reason":%q,"evidence_ref":%q},"historical":{}},`, tc.reason, tc.ref)
				return strings.Replace(replay(name), "{", "{"+coverage, 1)
			}
			return replay(name)
		}
		view, err := log.reader().Read(t.Context(), fixedClock)
		must(t, err)
		if view.Atomic || view.Coverage == nil || view.Coverage.Reason != tc.reason {
			t.Fatal("lost the separate status reply")
		}
		reports := view.TestReports(fixedClock)
		if tc.want {
			if view.Tests == nil || *view.Tests != (TestCounts{17, 2, 1}) || len(reports) != 1 {
				t.Fatal("lost matching test counts after snapshot refusal")
			}
		} else if view.Tests != nil || len(reports) != 0 {
			t.Fatal("reused stale or mismatched counts")
		}
	}
}
