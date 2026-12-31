package pyramid

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type recordedReply struct {
	Name  string
	Exit  int
	Reply json.RawMessage
}

func (r recordedReply) text() string {
	if r.Exit == 0 {
		return string(r.Reply)
	}
	return exit2 + string(r.Reply)
}

func recordedReplies(t *testing.T) map[string]recordedReply {
	t.Helper()
	f, err := os.Open("testdata/snapshots.jsonl")
	must(t, err)
	defer f.Close()
	all := map[string]recordedReply{}
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var r recordedReply
		must(t, json.Unmarshal(lines.Bytes(), &r))
		if all[r.Name].Name != "" || r.Exit != 0 && r.Exit != 2 {
			t.Fatal("unexpected sample", r.Name)
		}
		all[r.Name] = r
	}
	must(t, lines.Err())
	return all
}

// synthetic53s is a development build. It still calls itself 5.3.0 but answers
// with one atomic reply and offers the older queries as well.
func synthetic53s(t *testing.T, cfg Config) *trace {
	t.Helper()
	log := synthetic(t, cfg)
	log.extra = "[--snapshot] [--after CURSOR] [--event-limit EVENT_LIMIT]"
	return log
}

// publish gives the synthetic project the publication that a reply describes.
func publish(t *testing.T, cfg Config, reply []byte) {
	t.Helper()
	var d struct {
		Context nativeContext
		Status  struct{ Progress rawProgress }
	}
	must(t, json.Unmarshal(reply, &d))
	c := d.Context.value()
	dir := filepath.Join(cfg.Root, ".pyramid")
	must(t, os.RemoveAll(filepath.Join(dir, "events")))
	write(t, filepath.Join(dir, "project.json"), fmt.Sprintf(`{"schema":"pyramid-project-v1","format_version":3,"plan_id":%q,"created_at":"2026-12-20T00:00:00Z"}`, c.PlanID))
	id := fmt.Sprintf(`"plan_id":%q,"plan_revision":%d,"graph_version":%d`, c.PlanID, c.PlanRevision, c.GraphVersion)
	write(t, filepath.Join(dir, "head.json"), fmt.Sprintf(`{"schema":"pyramid-head-v1","context":{"id":%q,%s},"event":{"id":"head"}}`, c.ContextID, id))
	write(t, filepath.Join(dir, "events/head.json"), fmt.Sprintf(`{"schema":"pyramid-event-v1","id":"head","type":"coverage.collected","at":"2026-12-26T00:00:00Z",%s,"context_id":%q}`, id, c.ContextID))
	var nodes []string
	if p := d.Status.Progress; p.Primary != nil {
		for i := range *p.Primary {
			kind := "outcome"
			if i < *p.Executable {
				kind = "implementation"
			}
			nodes = append(nodes, fmt.Sprintf(`{"selection":"primary","kind":%q,"acceptance_criteria":[{}]}`, kind))
		}
	}
	write(t, filepath.Join(dir, "plan.json"), fmt.Sprintf(`{"plan_id":%q,"revision":%d,"nodes":[%s]}`, c.PlanID, c.PlanRevision, strings.Join(nodes, ",")))
}

// brief puts a view on one line. Unknown values print as "?", never as zero.
func brief(s Snapshot) string {
	total := func(list string, rows []string) string {
		n, known := s.Total(list, len(rows))
		if !known {
			return fmt.Sprintf("%d+?", len(rows))
		}
		return fmt.Sprint(n)
	}
	c := s.Current
	out := fmt.Sprintf("%s v%d %s ready=%s working=%s paused=%s blocked=%s", s.Lifecycle, s.Context.GraphVersion, strings.Join(slices.Concat(c.Serial, c.Working, c.Paused), ","),
		total("ready", c.Ready), total("working", c.Working), total("paused", c.Paused), total("blocked", c.Blocked))
	if p := s.Progress; p != nil {
		out += fmt.Sprintf(" done=%d/%d verified=%d/%d gates=%d/%d", p.Implemented, p.Executable, p.Verified, p.Primary, p.Passed, p.Gates)
	}
	if c.ClosureReady {
		out += " close"
	}
	if f := c.Focus; f != nil {
		out += fmt.Sprintf(" focus=%s:%t", f.Target, f.Ready)
	}
	for _, v := range s.Continuations {
		out += fmt.Sprintf(" saved=%t,%t", v.SavedCheckpoint, v.SavedHandoff)
	}
	if v := s.Coverage; v == nil {
		out += " | coverage ?"
	} else {
		out += " | " + v.Required
		if v.Scope != "" {
			out += fmt.Sprintf(" %s>=%d%%", v.Scope, v.Minimum)
		}
		out += " " + v.Reason
		if v.Covered != nil {
			out += fmt.Sprintf(" %d/%d %s", *v.Covered, *v.Total, strings.TrimPrefix(v.Evidence, "sha256:")[:8])
		}
		if v.Audit != "" {
			out += " audit=" + v.Audit
		}
	}
	if v := s.Proofs; v != nil {
		out += fmt.Sprintf(" | proofs %d,%d,%d", v.Current, v.Stale, v.Missing)
	} else {
		out += " | proofs ?"
	}
	if v := s.Activity; v != nil {
		attempts := "?"
		if v.Attempts != nil {
			attempts = fmt.Sprint(*v.Attempts)
		}
		out += fmt.Sprintf(" | %s %s,%d,%d", v.Status, attempts, v.Results, v.Unlinked)
	}
	return out
}

// Core's development build a0400720 gave these replies in one disposable
// project per group, after the steps in the comments. The expected lines were
// worked out from the steps. The plan has six primary nodes, of which three
// tasks and one gate are executable.
func TestRecordedStates(t *testing.T) {
	replies := recordedReplies(t)
	cfg := disposable(t)
	log := synthetic53s(t, cfg)
	const waiting = "blocked=3 done=0/4 verified=0/6 gates=0/1 focus=GATE-290:false"
	const legacy = " | unspecified unspecified | proofs ?"
	for _, test := range []struct{ name, want string }{
		// A plan that requires 90 of 100 project lines, never measured.
		{"cov-01-missing", "active v1 RESEARCH-101 ready=1 working=0 paused=0 " + waiting + " | required project>=90% missing | proofs 0,0,6"},
		// All work is done. The two outcomes above it still have no proof.
		{"cov-02-ready-for-audit", "active v12  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=3/6 gates=0/1 focus=GATE-290:false | required project>=90% missing | proofs 4,0,2"},
		// Measured 90 of 100, then the gate passed its audit.
		{"cov-05-audit-passed", "active v14  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=4/6 gates=1/1 focus=OUTCOME-010:false | required project>=90% passed 90/100 de3b4481 audit=pass | proofs 4,0,2"},
		// One source line edited. The graph version and the audit stay.
		{"cov-06-source-edited", "active v14  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=4/6 gates=1/1 focus=OUTCOME-010:false | required project>=90% stale audit=pass | proofs 2,2,2"},
		// Edit undone, measured 89 of 100. The earlier pass does not hide it.
		{"cov-07-below-minimum", "active v15  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=4/6 gates=1/1 focus=OUTCOME-010:false | required project>=90% below_minimum 89/100 c668b0dd audit=pass | proofs 4,0,2"},
		// Four runs that measured nothing. Two of them still reported 90/100.
		{"cov-08-exit", "active v16  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=4/6 gates=1/1 focus=OUTCOME-010:false | required project>=90% command_failed audit=pass | proofs 4,0,2"},
		{"cov-08-skip", "active v17  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=4/6 gates=1/1 focus=OUTCOME-010:false | required project>=90% tests_skipped audit=pass | proofs 4,0,2"},
		{"cov-08-fail", "active v18  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=4/6 gates=1/1 focus=OUTCOME-010:false | required project>=90% tests_failed audit=pass | proofs 4,0,2"},
		{"cov-08-missing-report", "active v19  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=4/6 gates=1/1 focus=OUTCOME-010:false | required project>=90% incomplete audit=pass | proofs 4,0,2"},
		// Measured 91 of 100, everything audited, then closed, then edited.
		{"cov-09-ready-to-close", "active v22  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=6/6 gates=1/1 close | required project>=90% passed 91/100 c08c491a audit=pass | proofs 6,0,0"},
		{"cov-10-closed", "completed v23  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=6/6 gates=1/1 | required project>=90% passed 91/100 c08c491a audit=pass | proofs 6,0,0"},
		{"cov-11-closed-source-edited", "completed v23  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=6/6 gates=1/1 | required project>=90% stale audit=pass | proofs 2,4,0"},
		// The gate failed its audit before any measurement. Measuring 90 of 100
		// afterwards does not change what the audit decided.
		{"ref-01-audit-failed-without-measurement", "active v13 GATE-290 ready=1 working=0 paused=0 blocked=0 done=3/4 verified=3/6 gates=0/1 focus=GATE-290:false | required project>=90% missing audit=fail | proofs 4,0,2"},
		{"ref-02-measured-after-failed-audit", "active v14 GATE-290 ready=1 working=0 paused=0 blocked=0 done=3/4 verified=3/6 gates=0/1 focus=GATE-290:false | required project>=90% passed 90/100 25778726 audit=fail | proofs 4,0,2"},
		// Release 5.3.0 created the plan, ran it and passed the gate. A minimum
		// was added later and then measured. The earlier pass is no audit of it,
		// the next one is.
		{"wrt-01-audited-by-530", "active v13  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=4/6 gates=1/1 focus=OUTCOME-010:false | unspecified unspecified | proofs 4,0,2"},
		{"wrt-02-gate-added-later", "active v14  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=3/6 gates=0/1 focus=GATE-290:false | required project>=90% missing | proofs 4,0,2"},
		{"wrt-03-measured", "active v15  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=3/6 gates=0/1 focus=GATE-290:true | required project>=90% passed 90/100 58aac51b | proofs 4,0,2"},
		{"wrt-04-audited-again", "active v16  ready=0 working=0 paused=0 blocked=0 done=4/4 verified=4/6 gates=1/1 focus=OUTCOME-010:false | required project>=90% passed 90/100 58aac51b audit=pass | proofs 4,0,2"},
		// A gate on changed lines: none, one edited, that one covered, then
		// the comparison base became unreadable.
		{"chg-01-no-applicable-lines", "active v2 RESEARCH-101 ready=1 working=0 paused=0 " + waiting + " | required changed>=90% no_applicable_lines 0/0 c941ae21 | proofs 0,0,6"},
		{"chg-02-edited", "active v2 RESEARCH-101 ready=1 working=0 paused=0 " + waiting + " | required changed>=90% stale | proofs 0,0,6"},
		{"chg-03-passed", "active v3 RESEARCH-101 ready=1 working=0 paused=0 " + waiting + " | required changed>=90% passed 1/1 01c0653e | proofs 0,0,6"},
		{"chg-04-baseline-unavailable", "active v3 RESEARCH-101 ready=1 working=0 paused=0 " + waiting + " | required changed>=90% baseline_unavailable | proofs 0,0,6"},
		// Measured 90 of 100, then the repository asked for 95.
		{"pol-01-repository-floor", "active v2 RESEARCH-101 ready=1 working=0 paused=0 " + waiting + " | required project>=90% policy_mismatch | proofs 0,0,6"},
		// An older plan: created, taken, checkpoint, paused.
		{"pln-01-fresh", "active v1 RESEARCH-101 ready=1 working=0 paused=0 " + waiting + legacy},
		{"pln-02-taken", "active v2 RESEARCH-101 ready=0 working=1 paused=0 " + waiting + " saved=false,false" + legacy},
		{"pln-03-checkpoint", "active v2 RESEARCH-101 ready=0 working=1 paused=0 " + waiting + " saved=true,false" + legacy},
		{"pln-04-paused", "active v3 RESEARCH-101 ready=0 working=0 paused=1 " + waiting + " saved=true,true" + legacy},
		// Pages of events that this reader never asks for change nothing.
		{"pln-05-events-page-1", "active v3 RESEARCH-101 ready=0 working=0 paused=1 " + waiting + " saved=true,true" + legacy},
		{"pln-06-events-page-all", "active v3 RESEARCH-101 ready=0 working=0 paused=1 " + waiting + " saved=true,true" + legacy},
		// Archived and restored. An archived plan offers no task, although
		// this reply still lists the one that would come next.
		{"shl-02-archived", "archived v2  ready=0 working=0 paused=0 blocked=0 done=0/4 verified=0/6 gates=0/1" + legacy},
		{"shl-03-restored", "active v3 RESEARCH-101 ready=1 working=0 paused=0 " + waiting + legacy},
	} {
		t.Run(test.name, func(t *testing.T) {
			sample, ok := replies[test.name]
			if !ok {
				t.Fatal("no sample")
			}
			publish(t, cfg, sample.Reply)
			log.respond = func(string) string { return sample.text() }
			view := log.pollAs(log.reader(), atomic)
			if got := brief(view); got != test.want {
				t.Fatalf("\nwant %s\ngot  %s", test.want, got)
			}
			if !view.Atomic || view.Activity != nil || view.Current.Conflicts != nil || len(view.Current.Parallel) != 0 {
				t.Fatal("unexpected fields", view.Atomic, view.Activity, view.Current)
			}
			// This reply never lists holds or conflicts of an active plan.
			_, holds := view.Omitted["holds"]
			_, conflicts := view.Omitted["conflicts"]
			if active := view.Lifecycle == "active"; holds != active || conflicts != active || (view.Current.Holds == nil) != active {
				t.Fatal("claimed to know every hold", view.Omitted, view.Current.Holds)
			}
		})
	}
}

// The counts are private and only read with an approved directory. A result
// without its attempt, an unreadable store and an empty one all differ.
func TestRecordedActivity(t *testing.T) {
	replies := recordedReplies(t)
	cfg := disposable(t)
	usage := filepath.Join(filepath.Dir(cfg.Root), "usage")
	log := synthetic53s(t, cfg)
	read := func(dir string) Snapshot {
		t.Helper()
		log.cfg.ActivityDir = dir
		view, err := log.reader().Read(t.Context(), fixedClock)
		must(t, err)
		return view
	}
	for name, want := range map[string]string{
		"act-01-two-attempts-one-result": "available 2,1,0",
		"act-02-failed-attempt":          "available 3,1,0",
		"act-03-store-unreadable":        "unavailable ?,1,1",
		"act-04-store-in-wal":            "unavailable ?,1,1",
		"act-05-unlinked-only":           "partial 0,1,1",
		"pln-01-fresh":                   "empty 0,0,0",
	} {
		publish(t, cfg, replies[name].Reply)
		log.respond = func(string) string { return replies[name].text() }
		if got := brief(read(usage)); !strings.HasSuffix(got, " | "+want) {
			t.Errorf("%s: want %s, got %s", name, want, got)
		}
		// Without approval the same reply says nothing about requests.
		if view := read(""); view.Activity != nil {
			t.Errorf("%s: read counts without approval", name)
		}
	}
	// The older queries have no such count, whatever the store holds.
	publish(t, cfg, []byte(`{"context":`+native+`}`))
	log.extra, log.respond = "", replay
	write(t, filepath.Join(cfg.Runtime, "scripts/pyramid.py"), "# released\n")
	if view := read(usage); view.Atomic || !reflect.DeepEqual(view.Activity, &Activity{Status: "unsupported"}) {
		t.Errorf("unexpected counts %+v", view.Activity)
	}
	if view := read(""); view.Activity != nil {
		t.Error("answered a question that nobody asked")
	}
}

const reply = `{"schema":"pyramid-snapshot-v1","state":"ok","capabilities":{"snapshot":true,"events":true,"proofs":true,"line_coverage":true,"activity":true},
 "context":` + native + `,"omitted":{},
 "status":{"intent":"I","outcome":"","lifecycle":"active","verification_mode":"candidate-bound","progress":{"passed_gates":99},
  "ready":["A","B"],"working":[],"paused":["TASK-1"],"blocked":["GATE-1"],"gates":[{"id":"GATE-1","verification":"passed"}]},
 "readiness":{"closure_ready":false,"closure_blockers":1,"focus":{"target":"GATE-1","ready":false,"blockers":1}},
 "frontier":{"max_agents":3,"groups":[{"task_ids":["A","B"],"recommended_subagents":1,"isolation":"PRIVATE"}],"serial":[]},
 "continuation":{"authority":"reference_only","nodes":[{"node":"TASK-1","execution":"paused","health":"clear","checkpoint_id":null,"has_handoff":true}]},
 "evidence":{"proofs":[{"node":"A","freshness":"missing"},{"node":"GATE-1","freshness":"stale"}],
  "line_coverage":{"applicability":"off","scope":null,"minimum":null,"current":{"valid":null,"reason":"off","evidence_ref":null,"covered":null,"total":null},"historical":{"verdict":null,"writer":null,"evidence_ref":null}}},
 "activity":{"status":"empty","attempt_count":0,"result_count":0,"unlinked_count":0,"truncated":false},"events":[],"cursor":"PRIVATE"}`

const metadata = `{"schema":"pyramid-snapshot-v1","state":"retry","reason":"changed","capabilities":{"snapshot":true}}`

func TestSnapshotReplies(t *testing.T) {
	edit := func(pairs ...string) string {
		text := strings.NewReplacer(pairs...).Replace(reply)
		if text == reply {
			panic("no change: " + pairs[0])
		}
		return text
	}
	refuse := func(pairs ...string) string { return exit2 + strings.NewReplacer(pairs...).Replace(metadata) }
	unavailable := refuse("changed", "unavailable")
	log := synthetic53s(t, disposable(t))
	before := recordedState(t, log.cfg)
	for _, test := range []struct {
		name  string
		reply []string // the last one repeats
		want  error
		calls int
	}{
		{"ok", []string{reply}, nil, 1},
		// A round that changed underneath is dropped at once. An unavailable
		// one gets a second chance, not a third.
		{"changed", []string{refuse()}, ErrChanged, 1},
		{"unavailable", []string{unavailable}, ErrInvalid, 2},
		{"unavailable-once", []string{unavailable, reply}, nil, 2},
		{"unavailable-then-changed", []string{unavailable, refuse()}, ErrChanged, 2},
		// Only a complete refusal in the known schema leads to other queries.
		{"refused", []string{refuse("retry", "unsupported", "changed", "contract")}, nil, 6},
		{"refused-size", []string{refuse("retry", "unsupported", "changed", "size")}, nil, 6},
		{"refused-then-success", []string{unavailable, refuse("retry", "unsupported")}, nil, 7},
		{"refused-by-later-schema", []string{refuse("retry", "unsupported", "-v1", "-v2")}, ErrInvalid, 1},
		{"refused-without-capability", []string{refuse("retry", "unsupported", "true", "false")}, ErrInvalid, 1},
		{"refused-successfully", []string{strings.TrimPrefix(refuse("retry", "unsupported"), exit2)}, ErrInvalid, 1},
		{"unknown-retry", []string{refuse("changed", "later")}, ErrInvalid, 1},
		{"old-cursor", []string{refuse("retry", "stale", "changed", "cursor")}, ErrInvalid, 1},
		{"unknown-state", []string{edit(`"ok"`, `"degraded"`)}, ErrInvalid, 1},
		{"no-state", []string{edit(`"state":"ok",`, "")}, ErrInvalid, 1},
		{"later-schema", []string{edit("snapshot-v1", "snapshot-v2")}, ErrInvalid, 1},
		{"failed-with-data", []string{exit2 + reply}, ErrInvalid, 1},
		{"crash", []string{exit2}, ErrInvalid, 1},
		{"text", []string{"usage: PRIVATE"}, ErrInvalid, 1},
		{"cut", []string{reply[:len(reply)/2]}, ErrInvalid, 1},
		{"duplicate", []string{edit(`"state":"ok"`, `"state":"retry","st\u0061te":"ok"`)}, ErrInvalid, 1},
		{"no-snapshot", []string{edit(`"snapshot":true`, `"snapshot":false`)}, ErrInvalid, 1},
		// Another plan, revision, version or publication.
		{"other-plan", []string{edit("PLAN-001", "PLAN-002")}, ErrChanged, 1},
		{"other-revision", []string{edit(`"plan_revision":2`, `"plan_revision":3`)}, ErrChanged, 1},
		{"other-version", []string{edit(`"graph_version":3`, `"graph_version":4`)}, ErrChanged, 1},
		{"other-context", []string{edit("CTX-B", "CTX-D")}, ErrChanged, 1},
		{"no-context", []string{edit(`"context":`+native+`,`, "")}, ErrChanged, 1},
		// "partial" and the list of omissions belong together.
		{"complete-with-omission", []string{edit(`"omitted":{}`, `"omitted":{"ready":3}`)}, ErrInvalid, 1},
		{"partial-without-omission", []string{edit(`"ok"`, `"partial"`)}, ErrInvalid, 1},
		{"no-omissions", []string{edit(`"omitted":{},`, "")}, ErrInvalid, 1},
		{"no-status", []string{edit(`"status":{"intent"`, `"other":{"intent"`)}, ErrInvalid, 1},
		{"no-readiness", []string{edit(`"readiness"`, `"other"`)}, ErrInvalid, 1},
		{"no-closure", []string{edit(`"closure_ready":false,`, "")}, ErrInvalid, 1},
		{"no-frontier", []string{edit(`"frontier"`, `"other"`)}, ErrInvalid, 1},
		{"no-serial", []string{edit(`"serial":[]`, `"serial":null`)}, ErrInvalid, 1},
		{"no-groups", []string{edit(`"groups":`, `"other":`)}, ErrInvalid, 1},
		{"no-continuation", []string{edit(`"continuation"`, `"other"`)}, ErrInvalid, 1},
		{"no-handoff-answer", []string{edit(`,"has_handoff":true`, "")}, ErrInvalid, 1},
		{"no-evidence", []string{edit(`"evidence":`, `"other":`)}, ErrInvalid, 1},
		{"claim", []string{edit("reference_only", "claim")}, ErrInvalid, 1},
		{"other-limit", []string{edit(`"max_agents":3`, `"max_agents":2`)}, ErrInvalid, 1},
		// A group that lost a member on its way must never be recommended.
		{"cut-group", []string{edit(`["A","B"],"recommended`, `["A"],"recommended`)}, ErrInvalid, 1},
		{"larger-group", []string{edit(`"recommended_subagents":1`, `"recommended_subagents":2`)}, ErrInvalid, 1},
		{"unlisted-member", []string{edit(`["A","B"],"recommended`, `["A","C"],"recommended`)}, ErrChanged, 1},
		{"forgotten-task", []string{edit(`"ready":["A","B"]`, `"ready":["A","B","C"]`)}, ErrChanged, 1},
		{"twice", []string{edit(`"serial":[]`, `"serial":["A"]`)}, ErrChanged, 1},
		{"running-and-paused", []string{edit(`"working":[]`, `"working":["TASK-1"]`)}, ErrChanged, 1},
		{"unknown-owner", []string{edit(`"working":[]`, `"working":["C"]`)}, ErrChanged, 1},
		{"unknown-gate", []string{edit(`"verification":"passed"`, `"verification":"waived"`)}, ErrInvalid, 1},
		{"unknown-lifecycle", []string{edit(`"lifecycle":"active"`, `"lifecycle":"frozen"`)}, ErrInvalid, 1},
		{"path", []string{edit(`"target":"GATE-1"`, `"target":"/tmp/PRIVATE"`)}, ErrInvalid, 1},
		{"proof-path", []string{edit(`{"node":"A"`, `{"node":"/tmp/PRIVATE"`)}, ErrInvalid, 1},
		{"proof-twice", []string{edit(`{"node":"A"`, `{"node":"GATE-1"`)}, ErrInvalid, 1},
		{"unknown-freshness", []string{edit(`"stale"`, `"fresh"`)}, ErrInvalid, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			asked := 0
			log.calls = nil
			log.respond = func(name string) string {
				if name != atomic {
					return replay(name)
				}
				asked++
				return test.reply[min(asked, len(test.reply))-1]
			}
			view, err := log.reader().Read(t.Context(), fixedClock)
			if !errors.Is(err, test.want) || len(log.calls) != test.calls {
				t.Fatalf("got %v after %q", err, log.calls)
			}
			if err != nil {
				if !reflect.DeepEqual(view, Snapshot{}) || strings.Contains(err.Error(), "PRIVATE") {
					t.Fatal("kept a part of the refused reply", err)
				}
			} else if fallback := test.calls > 5; view.Atomic == fallback || (view.Proofs == nil) != fallback || (view.Coverage == nil) != fallback || (len(view.Omitted) == 0) != fallback {
				t.Fatalf("mixed both kinds of replies: %+v", view)
			}
			if recordedState(t, log.cfg) != before {
				t.Fatal("wrote to the project")
			}
		})
	}
}

// Rows can be missing from a reply. Keep what is certain and count the rest,
// but never fill a gap with a zero or a recommendation.
func TestPartialSnapshot(t *testing.T) {
	log := synthetic53s(t, disposable(t))
	partial := func(omitted string, pairs ...string) Snapshot {
		t.Helper()
		text := strings.NewReplacer(append(pairs, `"state":"ok"`, `"state":"partial"`, `"omitted":{}`, `"omitted":`+omitted)...).Replace(reply)
		log.respond = func(string) string { return text }
		view, err := log.reader().Read(t.Context(), fixedClock)
		must(t, err)
		return view
	}
	total := func(s Snapshot, list string, rows []string) string {
		n, known := s.Total(list, len(rows))
		return fmt.Sprint(n, known)
	}
	view := partial(`{"ready":5,"groups":1,"serial":2,"blocked":40,"proofs":7}`, `["A","B"],"working"`, `["A","B","C"],"working"`)
	c := view.Current
	if got := []string{total(view, "ready", c.Ready), total(view, "blocked", c.Blocked), total(view, "working", c.Working), total(view, "holds", c.Holds)}; !slices.Equal(got, []string{"8 true", "41 true", "0 true", "0 false"}) {
		t.Fatal("wrong totals", got)
	}
	if !reflect.DeepEqual(c.Parallel, [][]string{{"A", "B"}}) || c.Serial != nil || *view.Omitted["proofs"] != 7 || *view.Proofs != (Proofs{0, 1, 1}) {
		t.Fatalf("lost a complete group or invented one: %+v", c)
	}
	// All groups were left out. The tasks are ready, how to start them is not
	// known, and nothing may be recommended.
	view = partial(`{"groups":1}`, `[{"task_ids":["A","B"],"recommended_subagents":1,"isolation":"PRIVATE"}]`, `[]`)
	if len(view.Current.Parallel)+len(view.Current.Serial) != 0 || len(view.Current.Ready) != 2 {
		t.Fatalf("recommended an incomplete frontier: %+v", view.Current)
	}
	// The private checkpoints were unreadable.
	view = partial(`{"continuation":null}`, `[{"node":"TASK-1","execution":"paused","health":"clear","checkpoint_id":null,"has_handoff":true}]`, `[]`)
	if _, short := view.Omitted["continuation"]; !short || len(view.Continuations) != 0 || !slices.Equal(view.Current.Paused, []string{"TASK-1"}) {
		t.Fatalf("lost the paused task: %+v", view)
	}
	// A claim outside the visible part of its list is still a claim.
	view = partial(`{"working":3}`, `"nodes":[`, `"nodes":[{"node":"TASK-9","execution":"working","health":"blocked","checkpoint_id":null,"has_handoff":false},`)
	if len(view.Continuations) != 2 || !slices.Equal(view.Current.Holds, []string{"TASK-9"}) || total(view, "holds", view.Current.Holds) != "1 false" || total(view, "working", view.Current.Working) != "3 true" {
		t.Fatalf("lost a blocked claim: %+v", view)
	}
	// Omissions that concern nothing this reader uses change nothing.
	view = partial(`{"activity":null,"events":null}`)
	if len(view.Omitted) != 2 || brief(view) == "" {
		t.Fatalf("unexpected omissions %v", view.Omitted)
	}
}

func TestCoverageAnswers(t *testing.T) {
	ref := "sha256:" + strings.Repeat("c", 64)
	n := func(v uint64) *uint64 { return &v }
	s := func(v string) *string { return &v }
	no := false
	base := func(edit func(*lineCoverage)) *lineCoverage {
		l := &lineCoverage{Applicability: "required", Scope: s("project"), Minimum: n(90)}
		must(t, json.Unmarshal([]byte(`{"current":{"valid":true,"reason":"passed","covered":90,"total":100},"historical":{"verdict":"pass","writer":"pyramid-coverage-v1"}}`), l))
		l.Current.Evidence, l.Historical.Evidence = &ref, &ref
		edit(l)
		return l
	}
	for _, test := range []struct {
		name string
		edit func(*lineCoverage)
		want *Coverage // nil for an answer that is unknown
		err  error
	}{
		{"passed", func(*lineCoverage) {}, &Coverage{"required", "project", 90, "passed", ref, n(90), n(100), "pass"}, nil},
		{"below", func(l *lineCoverage) {
			l.Current.Valid, l.Current.Reason, l.Current.Covered = &no, "below_minimum", n(89)
		}, &Coverage{"required", "project", 90, "below_minimum", ref, n(89), n(100), "pass"}, nil},
		{"not-measured", func(l *lineCoverage) { l.Current.Valid, l.Current.Reason = &no, "tests_failed" }, &Coverage{"required", "project", 90, "tests_failed", "", nil, nil, "pass"}, nil},
		{"later-reason", func(l *lineCoverage) { l.Current.Valid, l.Current.Reason = &no, "quarantined" }, &Coverage{"required", "project", 90, "quarantined", "", nil, nil, "pass"}, nil},
		{"failed-audit", func(l *lineCoverage) { l.Historical.Verdict, l.Historical.Evidence = s("fail"), nil }, &Coverage{"required", "project", 90, "passed", ref, n(90), n(100), "fail"}, nil},
		{"other-writer", func(l *lineCoverage) { l.Historical.Writer = s("pyramid-coverage-v2") }, &Coverage{"required", "project", 90, "passed", ref, n(90), n(100), "unknown"}, nil},
		{"no-audit", func(l *lineCoverage) { l.Historical.Writer, l.Historical.Verdict = nil, nil }, &Coverage{"required", "project", 90, "passed", ref, n(90), n(100), ""}, nil},
		{"later-applicability", func(l *lineCoverage) { l.Applicability = "conditional" }, nil, nil},
		{"no-applicability", func(l *lineCoverage) { l.Applicability = "" }, nil, nil},
		{"valid-without-pass", func(l *lineCoverage) { l.Current.Reason = "stale" }, nil, ErrInvalid},
		{"pass-without-valid", func(l *lineCoverage) { l.Current.Valid = nil }, nil, ErrInvalid},
		{"pass-below", func(l *lineCoverage) { l.Current.Covered = n(89) }, nil, ErrInvalid},
		{"below-above", func(l *lineCoverage) { l.Current.Valid, l.Current.Reason = &no, "below_minimum" }, nil, ErrInvalid},
		{"more-than-all", func(l *lineCoverage) { l.Current.Covered = n(101) }, nil, ErrInvalid},
		{"empty-pass", func(l *lineCoverage) { l.Current.Covered, l.Current.Total = n(0), n(0) }, nil, ErrInvalid},
		{"empty-project", func(l *lineCoverage) {
			l.Current.Reason, l.Current.Covered, l.Current.Total = "no_applicable_lines", n(0), n(0)
		}, nil, ErrInvalid},
		{"no-numbers", func(l *lineCoverage) { l.Current.Total = nil }, nil, ErrInvalid},
		{"no-evidence", func(l *lineCoverage) { l.Current.Evidence = nil }, nil, ErrInvalid},
		{"text-evidence", func(l *lineCoverage) { l.Current.Evidence = s("PRIVATE") }, nil, ErrInvalid},
		{"no-minimum", func(l *lineCoverage) { l.Minimum = nil }, nil, ErrInvalid},
		{"high-minimum", func(l *lineCoverage) { l.Minimum = n(101) }, nil, ErrInvalid},
		{"off-with-minimum", func(l *lineCoverage) { l.Applicability = "off" }, nil, ErrInvalid},
		{"other-scope", func(l *lineCoverage) { l.Scope = s("branch") }, nil, ErrInvalid},
		{"verdict-without-writer", func(l *lineCoverage) { l.Historical.Writer = nil }, nil, ErrInvalid},
		{"pass-without-record", func(l *lineCoverage) { l.Historical.Evidence = nil }, nil, ErrInvalid},
		{"unknown-verdict", func(l *lineCoverage) { l.Historical.Verdict = s("waived") }, nil, ErrInvalid},
		{"no-measurement", func(l *lineCoverage) { l.Current = nil }, nil, ErrInvalid},
		{"no-history", func(l *lineCoverage) { l.Historical = nil }, nil, ErrInvalid},
	} {
		got, err := base(test.edit).value()
		if err != test.err || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %+v %v", test.name, got, err)
		}
	}
	if got, err := (*lineCoverage)(nil).value(); got != nil || err != nil {
		t.Error("a runtime without this answer has none", got, err)
	}
}

// A refusal concerns one plan revision and one installation. Remember it for
// exactly these, so that each poll does not ask in vain.
func TestRefusalIsRemembered(t *testing.T) {
	cfg := disposable(t)
	log := synthetic53s(t, cfg)
	refused := exit2 + strings.NewReplacer("retry", "unsupported", "changed", "contract").Replace(metadata)
	log.respond = func(name string) string {
		if name == atomic {
			return refused
		}
		return replay(name)
	}
	read := func(earlier Snapshot, want ...string) Snapshot {
		t.Helper()
		calls := len(log.calls)
		view, err := log.reader().Refresh(t.Context(), fixedClock, earlier, false)
		must(t, err)
		if got := log.calls[calls:]; !slices.Equal(got, want) || view.Atomic {
			t.Fatalf("asked %q", got)
		}
		return view
	}
	first := read(Snapshot{}, append([]string{atomic}, separate...)...)
	second := read(first, separate...)
	read(second, separate...)
	replanned := second
	replanned.Context.PlanRevision--
	read(replanned, append([]string{atomic}, separate...)...)
	other := second
	other.Context.PlanID = "PLAN-000"
	read(other, append([]string{atomic}, separate...)...)
	write(t, filepath.Join(cfg.Runtime, "scripts/pyramid.py"), "# next build\n")
	read(second, append([]string{atomic}, separate...)...)
}

// An edit or a checkpoint cannot change the published history. Keep it, but
// never across another publication or another worktree.
func TestHistoryIsKept(t *testing.T) {
	for _, extra := range []string{"", "--snapshot"} {
		cfg := disposable(t)
		log := synthetic(t, cfg)
		log.extra = extra
		log.respond = func(name string) string {
			if name == atomic {
				return reply
			}
			return replay(name)
		}
		first := log.poll(log.reader(), 5)
		event := filepath.Join(cfg.Root, ".pyramid/events/ev1.json")
		saved, err := os.ReadFile(event)
		must(t, err)
		write(t, event, "PRIVATE")
		later := fixedClock.Add(time.Minute)
		next, err := log.reader().Refresh(t.Context(), later, first, true)
		must(t, err)
		if !reflect.DeepEqual(next, first) {
			t.Fatal("current state differs or history was read again")
		}
		other, moved := first, first
		other.WorktreeID = "wt_other"
		moved.Context.GraphVersion--
		for _, earlier := range []Snapshot{{}, other, moved} {
			if _, err := log.reader().Refresh(t.Context(), later, earlier, true); !errors.Is(err, ErrInvalid) {
				t.Fatal("kept the history of another reading", err)
			}
		}
		if _, err := log.reader().Refresh(t.Context(), later, first, false); !errors.Is(err, ErrInvalid) {
			t.Fatal("did not read the history", err)
		}
		write(t, event, string(saved))
		if next, err = log.reader().Refresh(t.Context(), later, first, false); err != nil || next.Observations[0].ObservedAt != later {
			t.Fatal("history not refreshed", err)
		}
	}
}

// A later runtime can both answer at once and repair while reading. Then the
// atomic query needs the same protection as the others.
func TestSnapshotNeverRepairs(t *testing.T) {
	cfg := disposable(t)
	log := synthetic54(t, cfg)
	log.extra += "[--snapshot]"
	log.respond = func(string) string { return reply }
	r := log.reader()
	if !r.repairs || !r.snapshot {
		t.Fatal("fixture lacks an ability")
	}
	if view, err := r.Read(t.Context(), fixedClock); err != nil || !view.Atomic || !slices.Equal(log.calls, []string{atomic}) {
		t.Fatal("no protected reading", err, log.calls)
	}
	marker := filepath.Join(cfg.Root, ".pyramid", selectionMarker)
	log.respond = func(string) string {
		write(t, marker, "{}")
		return reply
	}
	rejected(t, r, ErrChanged)
	if _, err := r.Read(t.Context(), fixedClock); !errors.Is(err, ErrRecovery) || len(log.calls) != 2 {
		t.Fatal("queried an interrupted project", err, log.calls)
	}
	must(t, os.Remove(marker))
	must(t, os.Remove(filepath.Join(cfg.Root, ".pyramid/lock")))
	if _, err := r.Read(t.Context(), fixedClock); err != ErrUnlocked || len(log.calls) != 2 {
		t.Fatal("queried without a lock", err, log.calls)
	}
}

func TestWorkerUsageScopeAndBounds(t *testing.T) {
	cfg := disposable(t)
	log := synthetic53s(t, cfg)
	reply := recordedReplies(t)["act-01-two-attempts-one-result"].Reply
	publish(t, cfg, reply)
	var doc map[string]any
	must(t, json.Unmarshal(reply, &doc))
	w := map[string]any{"source": "codex_app_server", "turns": 2, "input_tokens": 15, "output_tokens": 5,
		"cached_input_tokens": 0, "reasoning_output_tokens": 4, "total_tokens": 20}
	doc["activity"].(map[string]any)["worker_usage"] = w
	log.respond = func(string) string { b, e := json.Marshal(doc); must(t, e); return string(b) }
	view, err := log.reader().Read(t.Context(), fixedClock)
	must(t, err)
	if view.Activity != nil {
		t.Fatal("exposed worker usage without activity opt-in")
	}
	log.cfg.ActivityDir = filepath.Join(filepath.Dir(cfg.Root), "usage")
	view, err = log.reader().Read(t.Context(), fixedClock)
	must(t, err)
	if u := view.Activity.Worker; u == nil || *u.Total != 20 || *u.Cached != 0 || u.Turns != 2 {
		t.Fatal(u)
	}
	for field, bad := range map[string]any{"source": "unknown", "turns": 3, "total_tokens": 21, "input_tokens": nil, "cached_input_tokens": 16, "reasoning_output_tokens": 6, "output_tokens": 0} {
		old := w[field]
		w[field] = bad
		if _, err := log.reader().Read(t.Context(), fixedClock); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", field, err)
		}
		w[field] = old
	}
}
