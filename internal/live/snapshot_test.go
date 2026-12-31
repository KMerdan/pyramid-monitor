package live

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/engine/quality"
	"github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/internal/refresh"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/protocol/insights"
)

// observed is one project behind a service whose runtime answers at once.
type observed struct {
	*nativeFixture
	reg     *store.Registration
	src     *source
	replies map[string]recordedState
}

type recordedState struct {
	Name  string
	Exit  int
	Reply json.RawMessage
}

func newObserved(t *testing.T, first string, edit func(*Options)) *observed {
	t.Helper()
	f := newNative(t)
	put(t, filepath.Join(f.opts.Runtime, ".codex-plugin/plugin.json"), `{"name":"pyramid-task","version":"5.3.0"}`)
	put(t, filepath.Join(f.opts.Runtime, "replies/inspect.help"), "--project --status --full --continuation --parallel-ready --max-agents --snapshot --json")
	put(t, filepath.Join(f.opts.Runtime, "replies/models.help"), "{catalog,select}")
	o := &observed{nativeFixture: f, reg: f.project("a"), replies: map[string]recordedState{}}
	file, err := os.Open("../../adapter/pyramid/testdata/snapshots.jsonl")
	must(t, err)
	defer file.Close()
	for lines := bufio.NewScanner(file); lines.Scan(); {
		var r recordedState
		must(t, json.Unmarshal(lines.Bytes(), &r))
		o.replies[r.Name] = r
	}
	if edit != nil {
		edit(&o.opts)
	}
	o.publish(first)
	src, stop, err := start(t.Context(), []*store.Registration{o.reg}, o.opts, refresh.Config{PollOnly: true, Interval: time.Hour, Notice: o.opts.Notice})
	must(t, err)
	t.Cleanup(stop)
	o.src = src.(*source)
	o.read() // wait for the first attempt before anything changes
	return o
}

func (o *observed) answer(text string, exit int) {
	o.t.Helper()
	path := filepath.Join(o.opts.Runtime, "replies/snapshot")
	put(o.t, path, text)
	os.Remove(path + ".exit")
	if exit != 0 {
		put(o.t, path+".exit", "")
	}
}

// publish makes the project carry what the recorded reply describes.
func (o *observed) publish(name string) {
	o.t.Helper()
	r, ok := o.replies[name]
	if !ok {
		o.t.Fatal("no sample", name)
	}
	var d struct {
		Context struct {
			ID, PlanID             string
			PlanRevision, GraphVer int
		}
		Status struct {
			Progress struct{ Primary, Executable int }
		}
	}
	text := strings.NewReplacer(`"plan_id"`, `"PlanID"`, `"plan_revision"`, `"PlanRevision"`, `"graph_version"`, `"GraphVer"`).Replace(string(r.Reply))
	must(o.t, json.Unmarshal([]byte(text), &d))
	c, meta := d.Context, filepath.Join(o.reg.Root(), ".pyramid")
	id := fmt.Sprintf(`"plan_id":%q,"plan_revision":%d,"graph_version":%d`, c.PlanID, c.PlanRevision, c.GraphVer)
	must(o.t, os.RemoveAll(filepath.Join(meta, "events")))
	put(o.t, filepath.Join(meta, "head.json"), fmt.Sprintf(`{"schema":"pyramid-head-v1","context":{"id":%q,%s},"event":{"id":%q}}`, c.ID, id, name))
	put(o.t, filepath.Join(meta, "events", name+".json"), fmt.Sprintf(`{"schema":"pyramid-event-v1","id":%q,"type":"coverage.collected","at":"2026-12-20T00:00:00Z",%s,"context_id":%q}`, name, id, c.ID))
	nodes := slices.Repeat([]string{`{"selection":"primary","kind":"implementation","acceptance_criteria":[{}]}`}, d.Status.Progress.Executable)
	nodes = append(nodes, slices.Repeat([]string{`{"selection":"primary","kind":"outcome"}`}, d.Status.Progress.Primary-len(nodes))...)
	put(o.t, filepath.Join(meta, "plan.json"), fmt.Sprintf(`{"plan_id":%q,"revision":%d,"nodes":[%s]}`, c.PlanID, c.PlanRevision, strings.Join(nodes, ",")))
	o.answer(string(r.Reply), r.Exit)
}

func (o *observed) read() service.Snapshot {
	o.t.Helper()
	snap, err := o.src.Snapshot(o.t.Context(), o.reg)
	must(o.t, err)
	if !snap.Valid() {
		o.t.Fatalf("invalid snapshot %+v", snap)
	}
	return snap
}

// next waits for the reading after a change and lists the queries behind it.
func (o *observed) next() (service.Snapshot, []string) {
	o.t.Helper()
	prior, calls := o.read(), len(o.log())
	changes, done, err := o.src.Subscribe(o.t.Context(), o.reg, prior.Cursor)
	must(o.t, err)
	defer done()
	o.src.bindings[o.reg].Hint()
	select {
	case <-changes:
	case <-time.After(10 * time.Second):
		o.t.Fatalf("no notification after %q", o.log()[calls:])
	}
	return o.read(), o.log()[calls:]
}

func (o *observed) log() []string {
	return o.queryLog("calls")
}

func (o *observed) queryLog(name string) []string {
	o.t.Helper()
	data, err := os.ReadFile(filepath.Join(o.home, name))
	if err != nil && !os.IsNotExist(err) {
		o.t.Fatal(err)
	}
	var names []string
	for line := range strings.Lines(string(data)) {
		names = append(names, strings.TrimSpace(strings.TrimPrefix(line, o.reg.Root())))
	}
	return names
}

func show(m service.Metric) string {
	switch {
	case m.Value == nil:
		return m.Reason
	case m.State == "partial":
		return fmt.Sprint(*m.Value, "+")
	}
	return fmt.Sprint(*m.Value)
}

// What a client sees for the recorded states of Core. The gate describes the
// present sources, coverage_audit what an audit once decided. The expected
// values follow from the steps listed in the adapter's own test.
func TestRecordedStatesReachClients(t *testing.T) {
	o := newObserved(t, "pln-01-fresh", nil)
	names := []string{"coverage_required", "coverage_audit", "coverage_bp", "covered_lines", "total_lines", "threshold_bp", "proofs_current", "proofs_stale", "proofs_missing", "evidence_bp"}
	for _, test := range []struct{ name, action, blocker, gate, scope, proof, want string }{
		{"cov-01-missing", "serial RESEARCH-101", "", "unavailable", "project_lines", "", "1 no_evidence no_evidence no_evidence no_evidence 9000 0 0 6 0"},
		{"cov-02-ready-for-audit", "waiting ", "", "unavailable", "project_lines", "", "1 no_evidence no_evidence no_evidence no_evidence 9000 4 0 2 6666"},
		{"cov-05-audit-passed", "waiting ", "", "passed", "project_lines", "SHA256-DE3B4481C281", "1 1 9000 90 100 9000 4 0 2 6666"},
		{"cov-06-source-edited", "waiting ", "", "stale", "project_lines", "", "1 1 incomplete incomplete incomplete 9000 2 2 2 3333"},
		{"cov-07-below-minimum", "waiting ", "", "failed", "project_lines", "SHA256-C668B0DD8F4C", "1 1 8900 89 100 9000 4 0 2 6666"},
		{"cov-08-fail", "waiting ", "", "unavailable", "project_lines", "", "1 1 incomplete incomplete incomplete 9000 4 0 2 6666"},
		{"cov-08-skip", "waiting ", "", "unavailable", "project_lines", "", "1 1 incomplete incomplete incomplete 9000 4 0 2 6666"},
		{"cov-09-ready-to-close", "close ", "", "passed", "project_lines", "SHA256-C08C491A1975", "1 1 9100 91 100 9000 6 0 0 10000"},
		{"cov-10-closed", "complete ", "", "passed", "project_lines", "SHA256-C08C491A1975", "1 1 9100 91 100 9000 6 0 0 10000"},
		{"cov-11-closed-source-edited", "complete ", "", "stale", "project_lines", "", "1 1 incomplete incomplete incomplete 9000 2 4 0 3333"},
		{"ref-01-audit-failed-without-measurement", "serial GATE-290", "", "unavailable", "project_lines", "", "1 0 no_evidence no_evidence no_evidence 9000 4 0 2 6666"},
		{"ref-02-measured-after-failed-audit", "serial GATE-290", "", "passed", "project_lines", "SHA256-257787269287", "1 0 9000 90 100 9000 4 0 2 6666"},
		{"wrt-01-audited-by-530", "waiting ", "", "unavailable", "", "", "no_evidence no_evidence no_evidence no_evidence no_evidence no_evidence 4 0 2 6666"},
		{"wrt-02-gate-added-later", "waiting ", "", "unavailable", "project_lines", "", "1 no_evidence no_evidence no_evidence no_evidence 9000 4 0 2 6666"},
		{"wrt-03-measured", "review GATE-290", "", "passed", "project_lines", "SHA256-58AAC51B3CA5", "1 no_evidence 9000 90 100 9000 4 0 2 6666"},
		{"wrt-04-audited-again", "waiting ", "", "passed", "project_lines", "SHA256-58AAC51B3CA5", "1 1 9000 90 100 9000 4 0 2 6666"},
		{"chg-01-no-applicable-lines", "serial RESEARCH-101", "", "not_applicable", "changed_lines", "SHA256-C941AE21B8B4", "1 no_evidence no_evidence 0 0 9000 0 0 6 0"},
		{"chg-04-baseline-unavailable", "serial RESEARCH-101", "", "unavailable", "changed_lines", "", "1 no_evidence incomplete incomplete incomplete 9000 0 0 6 0"},
		{"pol-01-repository-floor", "serial RESEARCH-101", "", "unavailable", "project_lines", "", "1 no_evidence conflict conflict conflict 9000 0 0 6 0"},
		{"pln-02-taken", "working RESEARCH-101", "", "unavailable", "", "", "no_evidence no_evidence no_evidence no_evidence no_evidence no_evidence unsupported unsupported unsupported unsupported"},
		{"pln-04-paused", "paused RESEARCH-101", "", "unavailable", "", "", "no_evidence no_evidence no_evidence no_evidence no_evidence no_evidence unsupported unsupported unsupported unsupported"},
		{"shl-02-archived", "archived ", "", "unavailable", "", "", "no_evidence no_evidence no_evidence no_evidence no_evidence no_evidence unsupported unsupported unsupported unsupported"},
	} {
		o.publish(test.name)
		snap, calls := o.next()
		missing := test.name == "chg-04-baseline-unavailable"
		if missing {
			// If another test changed the directory above both, Core is asked
			// once more, since a denial there can be the reason as well.
			for deadline := time.Now().Add(10 * time.Second); snap.Freshness == "stale" && time.Now().Before(deadline); snap = o.read() {
				time.Sleep(time.Millisecond)
			}
			calls = slices.Compact(calls)
		}
		if held, err := o.src.bindings[o.reg].Snapshot(t.Context()); err != nil || held.Value.LacksBaseline() != missing {
			t.Errorf("%s: lacks the commit: %v, %v", test.name, !missing, err)
		}
		d := snap.Insights
		if snap.Freshness != "current" || d == nil || !slices.Equal(calls, []string{"snapshot"}) {
			t.Fatalf("%s: %s after %q", test.name, snap.Freshness, calls)
		}
		aliased := alias(o.reg.ID(), strings.TrimPrefix(test.action, d.Action+" "))
		if d.Action != strings.Fields(test.action)[0] || d.Task != aliased || d.Blocker != test.blocker || d.Gate != test.gate || d.Scope != test.scope || d.Proof != test.proof {
			t.Errorf("%s: %+v", test.name, d)
		}
		var got []string
		for _, name := range names {
			got = append(got, show(snap.Metrics[name]))
		}
		if text := strings.Join(got, " "); text != test.want {
			t.Errorf("%s:\nwant %s\ngot  %s", test.name, test.want, text)
		}
		for name, want := range map[string]string{"read.snapshot": "1", "current_proof": "not_collected", "linked_revision": "not_collected", "released": "not_collected", "model_attempts": "not_collected", "model_results": "not_collected"} {
			if got := show(snap.Metrics[name]); got != want {
				t.Errorf("%s: %s %s", test.name, name, got)
			}
		}
		if active := d.Lifecycle == "active"; active != (show(snap.Metrics["conflicts"]) == "unsupported") || active != (show(snap.Metrics["holds"]) == "unsupported") {
			t.Errorf("%s: claimed to know every hold", test.name)
		}
	}
}

// Every edit, checkpoint or request costs one query and no second look at the
// history. A refused, retried or damaged reply never turns into a mixture.
func TestSnapshotRounds(t *testing.T) {
	o := newObserved(t, "cov-07-below-minimum", func(opts *Options) { opts.Activity = filepath.Join(filepath.Dir(opts.Runtime), "usage") })
	good := o.read()
	if show(good.Metrics["coverage_bp"]) != "8900" || show(good.Metrics["model_attempts"]) != "no_evidence" || show(good.Metrics["model_results"]) != "0" || !slices.Equal(o.log(), []string{"snapshot"}) {
		t.Fatalf("unexpected first reading %+v after %q", good, o.log())
	}
	tracked := filepath.Join(o.reg.Root(), "tracked")
	store := filepath.Join(o.home, "usage/model-activity.sqlite3")
	for i, change := range []func(){
		func() { put(t, tracked, "edited") },
		func() {
			private, err := filepath.Glob(filepath.Join(o.opts.CheckpointDir, "*"))
			must(t, err)
			if len(private) != 0 {
				t.Fatal("unexpected checkpoints")
			}
			rev, err := pyramid.Probe(t.Context(), pyramid.Config{Root: o.reg.Root(), WorktreeID: o.reg.ID(), CheckpointDir: o.opts.CheckpointDir})
			must(t, err)
			put(t, filepath.Join(rev.Workspace, "task.head"), "one")
		},
		func() { put(t, store, "one") },
		func() { put(t, store, "two") },
	} {
		change()
		if snap, calls := o.next(); snap.Freshness != "current" || !slices.Equal(calls, []string{"snapshot"}) || snap.Cursor == good.Cursor {
			t.Fatalf("change %d: %s after %q", i, snap.Freshness, calls)
		}
	}
	reporter := func(snap service.Snapshot) string {
		t.Helper()
		r, err := o.src.Report(t.Context(), o.reg, time.Now().UTC(), service.Window{Start: "2026-01-05", End: "2026-01-12", TimeZone: "UTC"})
		must(t, err)
		if r.Cursor != snap.Cursor || r.Freshness != snap.Freshness {
			t.Fatal("report of another reading")
		}
		return show(r.Metrics["current.coverage_bp"])
	}
	now := o.read()
	if got := reporter(now); got != "8900" {
		t.Fatal("report lost the measurement", got)
	}

	// The sources changed while Core was reading, twice in a row. The earlier
	// numbers describe other sources and must go, what was decided stays.
	const failed = `{"schema":"pyramid-snapshot-v1","state":%q,"reason":%q,"capabilities":{"snapshot":true}}`
	o.answer(fmt.Sprintf(failed, "retry", "changed"), 2)
	put(t, tracked, "edited again")
	stale, calls := o.next()
	if stale.Freshness != "stale" || stale.Insights != nil || !stale.AsOf.Equal(now.AsOf) || !slices.Equal(calls, []string{"snapshot"}) {
		t.Fatalf("kept an outdated reading: %+v after %q", stale, calls)
	}
	for name, want := range map[string]string{
		"coverage_bp": "incomplete", "covered_lines": "incomplete", "total_lines": "incomplete", "evidence_bp": "incomplete",
		"proofs_current": "incomplete", "proofs_stale": "incomplete", "proofs_missing": "incomplete", "current_proof": "incomplete",
		"coverage_required": "1", "threshold_bp": "9000", "coverage_audit": "1", "gates": "1", "implemented": "4",
	} {
		if got := show(stale.Metrics[name]); got != want {
			t.Errorf("stale %s: %s", name, got)
		}
	}
	if got := reporter(stale); got != "not_collected" {
		t.Fatal("report shows an outdated measurement", got)
	}
	// Still unavailable. One more try per round, then wait for the next.
	o.answer(fmt.Sprintf(failed, "retry", "unavailable"), 2)
	// "calls" records the start of each query. Wait until both attempts have
	// consumed the failing reply and exit marker before installing a good one.
	failedBefore := len(o.queryLog("failed"))
	o.src.bindings[o.reg].Hint()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		attempts := o.queryLog("failed")[failedBefore:]
		if len(attempts) >= 2 {
			if !slices.Equal(attempts, []string{"snapshot", "snapshot"}) {
				t.Fatalf("unexpected retries: %q", attempts)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("did not finish both attempts: %q", attempts)
		}
	}
	if snap := o.read(); snap.Cursor != stale.Cursor {
		t.Fatal("announced the same failure twice")
	}
	o.answer(string(o.replies["cov-07-below-minimum"].Reply), 0)
	if snap, calls := o.next(); snap.Freshness != "current" || show(snap.Metrics["coverage_bp"]) != "8900" || !slices.Equal(calls, []string{"snapshot"}) {
		t.Fatalf("did not recover: %+v after %q", snap, calls)
	}

	// Another plan in the same place never shows a word of the earlier one.
	project := filepath.Join(o.reg.Root(), ".pyramid/project.json")
	text, err := os.ReadFile(project)
	must(t, err)
	o.answer(fmt.Sprintf(failed, "retry", "changed"), 2)
	put(t, project, strings.Replace(string(text), "2026-12-20", "2026-12-21", 1))
	o.src.bindings[o.reg].Hint()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := o.src.Snapshot(t.Context(), o.reg); errors.Is(err, refresh.ErrUnavailable) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("served the reading of the earlier plan")
		}
	}
}

// A reply can be right about a moment that is already over. Whatever happens
// while Core answers, the answer must not be shown as the present state.
func TestLateSnapshot(t *testing.T) {
	o := newObserved(t, "cov-05-audit-passed", nil)
	hook := func(script string) { put(t, filepath.Join(o.opts.Runtime, "replies/snapshot.hook"), script) }
	root := o.reg.Root()
	tracked := filepath.Join(root, "tracked")
	until := func(what string, done func(service.Snapshot, error) bool) service.Snapshot {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
			snap, err := o.src.Snapshot(t.Context(), o.reg)
			if err == nil && !snap.Valid() {
				t.Fatalf("invalid snapshot %+v", snap)
			}
			if done(snap, err) {
				return snap
			}
			if time.Now().After(deadline) {
				t.Fatalf("no %s: %+v %v", what, snap, err)
			}
		}
	}
	// The next answer describes the edited source. The first one measured the
	// source before that edit and still arrives as a success.
	first := o.read()
	hook(`echo later >> "$8/tracked"
/bin/cat "$HOME/replies/snapshot"
/bin/cp "$HOME/replies/after" "$HOME/replies/snapshot"
exit 0
`)
	o.publish("cov-06-source-edited")
	after, err := os.ReadFile(filepath.Join(o.opts.Runtime, "replies/snapshot"))
	must(t, err)
	put(t, filepath.Join(o.opts.Runtime, "replies/after"), string(after))
	o.answer(strings.Replace(string(o.replies["cov-05-audit-passed"].Reply), "90,", "99,", 1), 0)
	calls := len(o.log())
	put(t, tracked, "edited")
	changes, done, err := o.src.Subscribe(t.Context(), o.reg, first.Cursor)
	must(t, err)
	defer done()
	o.src.bindings[o.reg].Hint()
	<-changes
	seen := until("second answer", func(s service.Snapshot, err error) bool {
		if err == nil && s.Freshness == "current" && s.Cursor != first.Cursor {
			return true
		}
		if err != nil || s.Cursor != first.Cursor && s.Freshness != "stale" {
			t.Fatalf("showed the outdated answer %+v %v", s, err)
		}
		return false
	})
	if seen.Insights.Gate != "stale" || show(seen.Metrics["coverage_bp"]) != "incomplete" || len(o.log()) != calls+2 {
		t.Fatalf("%+v after %q", seen.Insights, o.log()[calls:])
	}

	// Another plan takes the place while Core still answers for this one.
	hook(`/usr/bin/sed -i '' 's/2026-12-20/2026-12-21/' "$8/.pyramid/project.json" 2>/dev/null || /bin/sed -i 's/2026-12-20/2026-12-21/' "$8/.pyramid/project.json"
`)
	put(t, tracked, "edited again")
	o.src.bindings[o.reg].Hint()
	until("withdrawal", func(s service.Snapshot, err error) bool {
		if err == nil && s.Cursor != seen.Cursor {
			t.Fatalf("explained the next plan with the earlier reading, %s", s.Freshness)
		}
		return errors.Is(err, refresh.ErrUnavailable)
	})
	o.src.bindings[o.reg].Hint()
	next := until("reading of the next plan", func(s service.Snapshot, err error) bool { return err == nil })
	if !next.AsOf.After(seen.AsOf) {
		t.Fatal("kept the time of the earlier plan")
	}

	// Access ends while Core answers. Nothing arrives and nothing is stored.
	hook(`: > "$HOME/asked"
while [ ! -e "$HOME/go" ]; do /bin/sleep 0.02; done
`)
	stored, err := o.reg.Snapshot(t.Context())
	must(t, err)
	o.publish("cov-09-ready-to-close")
	o.src.bindings[o.reg].Hint()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		if _, err := os.Lstat(filepath.Join(o.opts.Runtime, "asked")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no question")
		}
	}
	if stored.Events == 0 {
		t.Fatal("fixture stored nothing")
	}
	must(t, o.db.Revoke(t.Context(), o.reg.ID()))
	put(t, filepath.Join(o.opts.Runtime, "go"), "")
	if _, err := o.src.Snapshot(t.Context(), o.reg); !errors.Is(err, store.ErrScope) {
		t.Fatal("readable after its access ended", err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := o.src.Snapshot(t.Context(), o.reg); !errors.Is(err, store.ErrScope) {
		t.Fatal("a late answer restored access", err)
	}
	if _, err := o.reg.Snapshot(t.Context()); !errors.Is(err, store.ErrScope) {
		t.Fatal("stored history still readable", err)
	}
}

// A plan that does not fit into the atomic reply is still readable. Each later
// round then uses the older queries only.
func TestSnapshotRefusedByPlan(t *testing.T) {
	o := newObserved(t, "pln-01-fresh", nil)
	reply := string(o.replies["pln-01-fresh"].Reply)
	id := reply[strings.Index(reply, `"CTX-`)+1:][:36]
	for _, name := range []string{"validate", "status", "continuation", "frontier"} {
		path := filepath.Join(o.opts.Runtime, "replies", name)
		text, err := os.ReadFile(path)
		must(t, err)
		put(t, path, strings.ReplaceAll(string(text), "CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB", id))
	}
	if first := o.read(); show(first.Metrics["read.snapshot"]) != "1" {
		t.Fatal(first.Metrics["read.snapshot"])
	}
	o.answer(`{"schema":"pyramid-snapshot-v1","state":"unsupported","reason":"size","capabilities":{"snapshot":true}}`, 2)
	older := []string{"validate", "status", "continuation", "frontier"}
	for i, want := range [][]string{append([]string{"snapshot"}, older...), older, older} {
		put(t, filepath.Join(o.reg.Root(), "tracked"), fmt.Sprint(i))
		snap, calls := o.next()
		if snap.Freshness != "current" || !slices.Equal(calls, want) || show(snap.Metrics["read.snapshot"]) != "0" || show(snap.Metrics["holds"]) != "0" || show(snap.Metrics["conflicts"]) != "0" ||
			snap.Insights.Gate != "unavailable" || show(snap.Metrics["coverage_required"]) != "unsupported" || snap.Insights.Task != "TASK-101" {
			t.Fatalf("round %d: %+v after %q", i, snap, calls)
		}
	}
}

// A short list leaves the hint open instead of naming a task or a zero.
func TestShortListsGiveNoHint(t *testing.T) {
	n := func(v uint64) *uint64 { return &v }
	unknown := map[string]*uint64{"holds": nil, "conflicts": nil}
	with := func(list string, more *uint64) map[string]*uint64 {
		all := map[string]*uint64{list: more}
		for name := range unknown {
			all[name] = nil
		}
		return all
	}
	for _, test := range []struct {
		name          string
		current       pyramid.Readiness
		omitted       map[string]*uint64
		action, task  string
		blocker       string
		holds         string
		ready, paused string
	}{
		{"blocked for unknown reasons", pyramid.Readiness{Blocked: []string{"TASK-1"}}, unknown, "resolve", "TASK-1", "unknown", "unsupported", "0", "0"},
		{"blocked by its executor", pyramid.Readiness{Blocked: []string{"TASK-1"}, Holds: []string{"TASK-2"}}, unknown, "resolve", "TASK-2", "blocked", "1+", "0", "0"},
		{"no complete group left", pyramid.Readiness{Ready: []string{"TASK-1", "TASK-2"}, Paused: []string{"TASK-3"}}, with("groups", n(1)), "waiting", "", "", "unsupported", "2", "1"},
		{"more ready than listed", pyramid.Readiness{Ready: []string{"TASK-1"}, Serial: []string{"TASK-1"}}, with("ready", n(20)), "serial", "TASK-1", "", "unsupported", "21", "0"},
		{"uncounted", pyramid.Readiness{Ready: []string{"TASK-1"}, Serial: []string{"TASK-1"}}, with("ready", nil), "serial", "TASK-1", "", "unsupported", "1+", "0"},
		{"uncounted and unseen", pyramid.Readiness{Working: []string{"TASK-1"}}, with("paused", nil), "working", "TASK-1", "", "unsupported", "0", "incomplete"},
	} {
		d, m := &insights.Details{}, map[string]service.Metric{}
		describe(d, m, pyramid.Snapshot{Current: test.current, Omitted: test.omitted, Lifecycle: "active", Atomic: true}, quality.Report{})
		if !d.Valid() || d.Action != test.action || d.Task != test.task || d.Blocker != test.blocker || show(m["holds"]) != test.holds ||
			show(m["ready"]) != test.ready || show(m["paused"]) != test.paused || show(m["conflicts"]) != "unsupported" {
			t.Errorf("%s: %+v holds %s ready %s paused %s", test.name, d, show(m["holds"]), show(m["ready"]), show(m["paused"]))
		}
	}
	// Totals of gates survive a short list, saved work is not counted then.
	p := pyramid.Snapshot{Lifecycle: "active", Current: pyramid.Readiness{Paused: []string{"TASK-1"}}, Omitted: map[string]*uint64{"gates": n(4), "continuation": nil},
		RecordedGates: []pyramid.Gate{{ID: "GATE-1", Verification: "passed"}}, Progress: &pyramid.Progress{Primary: 9, Executable: 9, Gates: 5, Passed: 3},
		Continuations: []pyramid.Continuation{{Node: "TASK-1", SavedCheckpoint: true, SavedHandoff: true}}}
	d, m := &insights.Details{}, map[string]service.Metric{}
	describe(d, m, p, quality.Report{})
	if show(m["gates"]) != "5" || show(m["recorded_passes"]) != "3" || d.Checkpoint != 0 || d.Handoff != 0 {
		t.Fatalf("%s gates, %s passed, %+v", show(m["gates"]), show(m["recorded_passes"]), d)
	}
	p.Progress = nil
	describe(d, m, p, quality.Report{})
	if show(m["recorded_passes"]) != "1+" {
		t.Fatal(m["recorded_passes"])
	}
}

// Requests, accepted results and results without a request are three counts.
// None of them is a cost, and no record is not a zero.
func TestModelRequestCounts(t *testing.T) {
	n := func(v uint64) *uint64 { return &v }
	for _, test := range []struct {
		activity *pyramid.Activity
		want     string
	}{
		{nil, "not_collected not_collected not_collected"},
		{&pyramid.Activity{Status: "unsupported"}, "unsupported unsupported unsupported"},
		{&pyramid.Activity{Status: "available", Attempts: n(3), Results: 1}, "3 1 0"},
		{&pyramid.Activity{Status: "available", Attempts: n(256), Results: 9, Truncated: true}, "256+ 9+ incomplete"},
		{&pyramid.Activity{Status: "empty", Attempts: n(0)}, "no_evidence 0 0"},
		{&pyramid.Activity{Status: "partial", Attempts: n(0)}, "incomplete incomplete incomplete"},
		{&pyramid.Activity{Status: "partial", Attempts: n(0), Results: 1, Unlinked: 1}, "incomplete 1+ 1+"},
		{&pyramid.Activity{Status: "partial", Attempts: n(2), Results: 1, Unlinked: 1}, "2+ 1+ 1+"},
		{&pyramid.Activity{Status: "unavailable", Results: 1, Unlinked: 1}, "incomplete 1+ 1+"},
	} {
		m := map[string]service.Metric{}
		requests(m, test.activity)
		got := fmt.Sprint(show(m["model_attempts"]), " ", show(m["model_results"]), " ", show(m["model_unlinked"]))
		if got != test.want || len(m) != 3 {
			t.Errorf("%+v: %s", test.activity, got)
		}
	}
}

// A client accepts 128 metrics. Fill every source at once.
func TestFullestReadingFitsTheProtocol(t *testing.T) {
	at := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	n := func(v uint64) *uint64 { return &v }
	c := pyramid.Context{PlanID: "PLAN-001", PlanRevision: 1, GraphVersion: 3, ContextID: "c"}
	p := pyramid.Snapshot{WorktreeID: "w", Lifecycle: "active", Context: c, Atomic: true,
		Current:  pyramid.Readiness{Ready: []string{"A", "B"}, Parallel: [][]string{{"A", "B"}}},
		Progress: &pyramid.Progress{Primary: 4, Executable: 3, Implemented: 2, Verified: 1},
		Coverage: &pyramid.Coverage{Required: "required", Scope: "project", Minimum: 90, Reason: "passed", Covered: n(9), Total: n(10), Audit: "pass"},
		Proofs:   &pyramid.Proofs{Current: 1, Stale: 1, Missing: 1}, Activity: &pyramid.Activity{Status: "available", Attempts: n(1)},
		Omitted: map[string]*uint64{"holds": nil, "conflicts": nil},
	}
	p.Activity.Worker = &pyramid.WorkerUsage{Source: "codex_app_server", Turns: 1, Input: n(10), Cached: n(5), Output: n(2), Reasoning: n(1), Total: n(12)}
	context := c
	context.GraphVersion = 1
	p.Observations = []pyramid.Observation{{Source: "pyramid.core", Schema: "monitor-observation-v1", WorktreeID: "w", Provenance: pyramid.Provenance{Basis: "published", Adapter: "pyramid"},
		Type: "pyramid.audit.pass", ID: "1", Pyramid: context, Time: at, ObservedAt: at, Data: pyramid.Evidence{Subject: "A"}}}
	for i, model := range []string{"claude-opus-9", "claude-sonnet-9", "claude-haiku-9", "gpt-5", "gpt-5-codex", "gpt-4", "gemini-9", "deepseek-9", "qwen-9", "private", ""} {
		p.Usage = append(p.Usage, usage.Evidence{WorktreeID: "w", Source: []string{"codex", "claude", "opencode"}[i%3], ID: fmt.Sprint(i), Kind: usage.Request, At: at, ObservedAt: at, Freshness: "current",
			Model: model, Input: usage.Known(1), Output: usage.Known(1), CachedInput: usage.Known(1), ReasoningOutput: usage.Known(1), Identity: usage.Identity{TurnID: fmt.Sprint(i), Session: "s"}})
	}
	v := sample{native: p, observed: at}
	must(t, v.prepare(t.Context(), "w"))
	for _, name := range []string{"batch_size", "missing_versions", "coverage_bp", "evidence_bp", "model_attempts", "provider.opencode", "model.other", "model.unknown", "attempts.auditor"} {
		if _, ok := v.metrics[name]; !ok {
			t.Error("fixture lacks", name)
		}
	}
	// Added by the collector and by claims that another plan disputes.
	for _, name := range []string{"history.codex", "history.claude", "history.opencode", "meter.codex", "meter.receipts", "meter.worker", "meter.incomplete", "unassigned_tokens.shared_turn", "unassigned_tokens.foreign_plan"} {
		v.metrics[name] = known(1)
	}
	if show(v.metrics["worker.total_tokens"]) != "12" || show(v.metrics["measured_tokens"]) != "22" {
		t.Fatal("worker and request counters must be disjoint views")
	}
	t.Logf("%d of 128 metrics", len(v.metrics))
	snap := service.Snapshot{Cursor: "c", AsOf: at, Freshness: "current", Metrics: v.metrics, Insights: v.insights}
	if len(v.metrics) < 90 || !snap.Valid() {
		t.Fatalf("%d metrics", len(v.metrics))
	}
}

func TestWorkerSubtotalOnly(t *testing.T) {
	n := func(v uint64) *uint64 { return &v }
	a := &pyramid.Activity{Status: "available", Attempts: n(2), Worker: &pyramid.WorkerUsage{
		Source: "codex_app_server", Turns: 1, Input: n(16), Cached: n(0), Output: n(5), Reasoning: n(1), Total: n(21),
	}}
	m := map[string]service.Metric{}
	requests(m, a)
	for k, want := range map[string]string{
		"turns": "1+", "input_tokens": "16+", "cached_input_tokens": "0+", "output_tokens": "5+",
		"reasoning_output_tokens": "1+", "total_tokens": "21+",
	} {
		if got := show(m["worker."+k]); got != want {
			t.Errorf("%s: got %s, want %s", k, got, want)
		}
	}
	if len(m) != 9 {
		t.Fatal("unexpected worker metrics", m)
	}
}
