//go:build integration

package pyramid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// A runtime with the atomic reply answers the older queries as well. This
// project can be read in both ways at any time.
type twofold struct {
	*trace
	base        string
	once, older *Reader
}

func newTwofold(t *testing.T, plan string) *twofold {
	t.Helper()
	cfg := disposable(t)
	p := &twofold{base: filepath.Dir(cfg.Root)}
	cfg.Runtime, cfg.Python = os.Getenv("PYRAMID_TEST_RUNTIME"), os.Getenv("PYRAMID_TEST_PYTHON")
	cfg.ActivityDir = filepath.Join(p.base, "usage")
	if !canonical(cfg.Runtime) || !filepath.IsAbs(cfg.Python) {
		t.Fatal("provide a trusted PYRAMID_TEST_RUNTIME and PYRAMID_TEST_PYTHON")
	}
	words, err := (&Reader{config: cfg, run: execute}).help(t.Context(), "inspect")
	must(t, err)
	if !slices.Contains(words, "--snapshot") {
		t.Skip("this runtime has no atomic reply")
	}
	p.trace = &trace{cfg: cfg, t: t}
	if plan == "" {
		plan = filepath.Join(cfg.Runtime, "assets/example-plan.json")
	} else {
		write(t, filepath.Join(p.base, "plan.json"), p.gated(plan))
		plan = filepath.Join(p.base, "plan.json")
	}
	p.core(0, "create", "--mode", "greenfield", "--actor", "planner", "--plan", plan)
	p.bindBoth()
	return p
}

func (p *twofold) bindBoth() {
	p.t.Helper()
	p.once = p.reader()
	older := *p.once
	older.snapshot = false
	p.older = &older
}

// gated asks for 90 percent of the project's lines. Its test command reports
// as many covered lines as the control file says.
func (p *twofold) gated(asset string) string {
	t := p.t
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(p.cfg.Runtime, "assets", asset))
	must(t, err)
	var plan map[string]any
	must(t, json.Unmarshal(raw, &plan))
	runner := filepath.Join(p.base, "measure.py")
	write(t, runner, `import json, pathlib, sys
hits = int(pathlib.Path(sys.argv[3]).read_text())
pathlib.Path(sys.argv[1]).write_text(json.dumps({"files": {"src/executor/entry.py": {
    "executed_lines": list(range(1, hits + 1)), "missing_lines": list(range(hits + 1, 101))}}}))
pathlib.Path(sys.argv[2]).write_text('<testsuite tests="1"><testcase name="probe"/></testsuite>')
`)
	write(t, filepath.Join(p.cfg.Root, "src/executor/entry.py"), strings.Repeat("x = 1\n", 100))
	plan["schema_version"] = 3
	plan["coverage_gate"] = map[string]any{"scope": "project", "minimum": 90, "include": []string{"src/**/*.py"}, "exclude": []string{},
		"format": "coverage-json", "command": []string{p.cfg.Python, runner, "{report}", "{junit}", filepath.Join(p.base, "control")}}
	raw, err = json.Marshal(plan)
	must(t, err)
	return string(raw)
}

func (p *twofold) core(code int, command string, args ...string) []byte {
	p.t.Helper()
	cfg := p.cfg
	argv := append([]string{"-E", "-s", "-S", "-B", filepath.Join(cfg.Runtime, "scripts/pyramid.py"), command, "--project", cfg.Root}, args...)
	cmd := exec.CommandContext(p.t.Context(), cfg.Python, append(argv, "--json")...)
	cmd.Dir = cfg.Runtime
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + p.base, "PYRAMID_CHECKPOINT_DIR=" + cfg.CheckpointDir, "PYRAMID_USAGE_DIR=" + cfg.ActivityDir,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0", "PYRAMID_USAGE=off"}
	out, err := cmd.Output()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
		p.t.Fatalf("fixture %s %v: %v\n%s", command, args, err, out)
	}
	return out
}

func (p *twofold) measure(hits, code int) {
	p.t.Helper()
	write(p.t, filepath.Join(p.base, "control"), fmt.Sprint(hits))
	p.core(code, "coverage", "--collect", "--actor", "collector")
}

func (p *twofold) checkpoint(node, note string) {
	p.t.Helper()
	var detail struct {
		Nodes []struct {
			Guard    string
			Previous string `json:"checkpoint_id"`
		}
	}
	must(p.t, json.Unmarshal(p.core(0, "inspect", "--continuation", node), &detail))
	delta := filepath.Join(p.base, "delta.json")
	write(p.t, delta, fmt.Sprintf(`{"summary":%q,"recommended_first_action":"PRIVATE"}`, note))
	args := []string{"--actor", "fixture", "--node", node, "--expected-guard", detail.Nodes[0].Guard, "--delta", delta}
	if previous := detail.Nodes[0].Previous; previous != "" {
		args = append(args, "--previous", previous)
	}
	p.core(0, "checkpoint", args...)
}

// compare reads one state in both ways and returns the atomic view.
func (p *twofold) compare(step, want string) Snapshot {
	t := p.t
	t.Helper()
	once := p.pollAs(p.once, atomic)
	before := recordedState(t, p.cfg)
	older, err := p.older.Read(t.Context(), fixedClock)
	must(t, err)
	if before != recordedState(t, p.cfg) {
		t.Fatal(step, "changed by the older queries")
	}
	completePublication(t, once)
	if !once.Atomic || older.Atomic {
		t.Fatal(step, "read in the wrong way")
	}
	// Only the older queries list holds and conflicts. The atomic reply may
	// know fewer of them, but then it has to say so.
	for _, id := range once.Current.Holds {
		if !slices.Contains(older.Current.Holds, id) {
			t.Fatal(step, "invented the hold", id)
		}
	}
	if _, certain := once.Total("holds", len(once.Current.Holds)); certain && len(once.Current.Holds) != len(older.Current.Holds) {
		t.Fatal(step, "hid a hold")
	}
	// Only the atomic reply identifies the nodes missing proofs. Neither
	// fixture submits evidence, even when its coverage command passes.
	if older.Proofs != nil || older.proofRows != nil {
		t.Fatal(step, "inferred proofs from separate queries")
	}
	if once.VerificationMode == "candidate-bound" {
		missing := map[string]string{
			"INTENT-001": "missing", "OUTCOME-010": "missing", "RESEARCH-101": "missing",
			"CONTRACT-102": "missing", "TASK-201": "missing", "GATE-290": "missing",
		}
		if !reflect.DeepEqual(once.proofRows, missing) || once.Proofs == nil || *once.Proofs != (Proofs{Missing: 6}) {
			t.Fatal(step, "incorrect proof rows or totals")
		}
	} else if once.Proofs != nil || once.proofRows != nil {
		t.Fatal(step, "inferred proofs for an unbound plan")
	}
	shared := func(s Snapshot) Snapshot {
		s.Atomic, s.Omitted, s.Proofs, s.Activity, s.refused = false, nil, nil, nil, build{}
		s.proofRows = nil
		s.Current.Holds, s.Current.Conflicts = nil, nil
		return s
	}
	if a, b := shared(once), shared(older); !reflect.DeepEqual(a, b) {
		t.Fatalf("%s: both readings differ\n%+v\n%+v", step, a, b)
	}
	if got := brief(once); !strings.Contains(got, want) {
		t.Fatalf("%s: want %q in %s", step, want, got)
	}
	return once
}

func TestBothReadingsOfMeasuredPlan(t *testing.T) {
	p := newTwofold(t, "example-harness-plan.json")
	source := filepath.Join(p.cfg.Root, "src/executor/entry.py")
	const gate = " | required project>=90% "
	created := p.compare("created", gate+"missing | proofs 0,0,6 | empty 0,0,0")
	p.measure(90, 0)
	passed := p.compare("measured", gate+"passed 90/100 ")
	if passed.Context.GraphVersion != created.Context.GraphVersion+1 || passed.Observations[1].Type != "pyramid.coverage.collected" ||
		passed.Observations[1].Data != (Evidence{Phase: "test"}) {
		t.Fatalf("unexpected record %+v", passed.Observations)
	}
	write(t, source, strings.Repeat("x = 1\n", 99)+"x = 2\n")
	if stale := p.compare("edited", gate+"stale | proofs"); stale.Context != passed.Context || stale.Coverage.Covered != nil {
		t.Fatal("an edit published something or kept the numbers")
	}
	write(t, source, strings.Repeat("x = 1\n", 100))
	p.compare("restored", gate+"passed 90/100 ")
	p.measure(89, 1)
	p.compare("below", gate+"below_minimum 89/100 ")
	p.core(0, "take", "--actor", "fixture", "--node", "RESEARCH-101")
	p.core(0, "update", "--actor", "fixture", "--node", "RESEARCH-101", "--status", "blocked", "--reason", "synthetic")
	if held := p.compare("blocked", " saved=false,false"); !slices.Equal(held.Current.Holds, []string{"RESEARCH-101"}) {
		t.Fatalf("lost the executor's report: %+v", held.Current)
	}
}

func TestBothReadingsOfOlderPlan(t *testing.T) {
	p := newTwofold(t, "")
	const open = " | unspecified unspecified | proofs ? | empty 0,0,0"
	p.compare("created", "active v1 RESEARCH-101 ready=1")
	p.core(0, "archive", "--actor", "planner", "--reason", "synthetic")
	p.compare("archived", "archived v2  ready=0 working=0 paused=0 blocked=0")
	p.core(0, "restore", "--actor", "planner", "--reason", "synthetic", "--archive", "PLAN-001")
	p.compare("restored", "active v3 RESEARCH-101 ready=1")
	p.core(0, "take", "--actor", "fixture", "--node", "RESEARCH-101")
	p.compare("taken", "active v4 RESEARCH-101 ready=0 working=1")
	p.checkpoint("RESEARCH-101", "PRIVATE")
	p.compare("checkpoint", " saved=true,false"+open)
	p.core(0, "pause", "--actor", "fixture", "--node", "RESEARCH-101", "--reason", "hold", "--handoff", filepath.Join(p.cfg.Runtime, "assets/example-handoff-draft.json"))
	p.compare("paused", "active v5 RESEARCH-101 ready=0 working=0 paused=1")
}

// The atomic reply holds for the moment inside Core. Change something before
// the reader looks again. Nothing of the reply may be used then. Git can do
// that at any time. Core has to wait until the query is over, since the reader
// shares the lock until then.
func TestChangesDuringSnapshot(t *testing.T) {
	p := newTwofold(t, "")
	p.core(0, "take", "--actor", "fixture", "--node", "RESEARCH-101")
	var change func()
	at, replied := "", false
	bindReader := func() *Reader {
		r, err := bind(t.Context(), p.cfg, func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
			do := func(now string) {
				if change != nil && at == now {
					change()
					change = nil
				}
			}
			if replied {
				do("after")
			}
			out, err := p.run(ctx, cmd)
			if replied = slices.Contains(cmd.Args, "--snapshot"); replied {
				do("during")
			}
			return out, err
		})
		must(t, err)
		return r
	}
	r := bindReader()
	branch := func() {
		gitSetup(t, p.cfg.Root, "switch", "-qC", "other")
		gitSetup(t, p.cfg.Root, "switch", "-q", "main")
	}
	for _, test := range []struct {
		name, at string
		change   func()
		rebind   bool
	}{
		{"checkpoint", "after", func() { p.checkpoint("RESEARCH-101", "one") }, false},
		{"next checkpoint", "after", func() { p.checkpoint("RESEARCH-101", "two") }, false},
		{"release", "after", func() { p.core(0, "update", "--actor", "fixture", "--node", "RESEARCH-101", "--status", "release") }, false},
		{"branch and back", "during", branch, false},
		{"branch and back again", "after", branch, false},
		{"another plan", "after", func() {
			p.core(0, "archive", "--actor", "planner", "--reason", "synthetic")
			must(t, os.Rename(filepath.Join(p.cfg.Root, ".pyramid"), filepath.Join(p.base, "retired")))
			p.core(0, "create", "--mode", "greenfield", "--actor", "planner", "--plan", filepath.Join(p.cfg.Runtime, "assets/example-plan.json"))
		}, true},
	} {
		change, at = test.change, test.at
		calls := len(p.calls)
		rejected(t, r, ErrChanged)
		if change != nil || len(p.calls) != calls+1 {
			t.Fatalf("%s: %q", test.name, p.calls[calls:])
		}
		if test.rebind {
			rejected(t, r, ErrChanged)
			r = bindReader()
		}
		view, err := r.Read(t.Context(), fixedClock)
		if err != nil || !view.Atomic {
			t.Fatalf("%s: no reading afterwards: %v", test.name, err)
		}
	}
}

// Real writers and an atomic reader at the same time. Each complete reading
// belongs to exactly one publication, and every change succeeds.
func TestSnapshotsDuringChanges(t *testing.T) {
	p := newTwofold(t, "")
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		node := []string{"--actor", "fixture", "--node", "RESEARCH-101"}
		do := func(command string, args ...string) { p.core(0, command, append(slices.Clone(node), args...)...) }
		do("take")
		for i := range 4 {
			p.checkpoint("RESEARCH-101", fmt.Sprint(i))
		}
		do("pause", "--reason", "hold", "--handoff", filepath.Join(p.cfg.Runtime, "assets/example-handoff-draft.json"))
		do("resume")
		do("update", "--status", "blocked", "--reason", "synthetic")
	}()
	// What each publication looks like, by graph version.
	states := []string{1: "ready=1 working=0 paused=0 blocked=3", 2: "ready=0 working=1 paused=0 blocked=3", 3: "ready=0 working=0 paused=1 blocked=3",
		4: "ready=0 working=1 paused=0 blocked=3", 5: "ready=0 working=0 paused=0 blocked=4"}
	reads, refused, version := 0, 0, 0
	for running := true; running; {
		select {
		case <-finished:
			running = false
		default:
		}
		view, err := p.once.Read(t.Context(), fixedClock)
		if err != nil {
			if !errors.Is(err, ErrBusy) && !errors.Is(err, ErrChanged) && !errors.Is(err, ErrInvalid) {
				t.Fatalf("unexpected failure %v", err)
			}
			refused++
			continue
		}
		completePublication(t, view)
		if v := view.Context.GraphVersion; v < version || !strings.Contains(brief(view), states[v]) || (len(view.Continuations) == 1) != (v > 1) {
			t.Fatalf("mixed two publications: %s", brief(view))
		}
		reads, version = reads+1, view.Context.GraphVersion
	}
	if view := p.compare("finished", states[5]); !slices.Equal(view.Current.Holds, []string{"RESEARCH-101"}) || version != 5 {
		t.Fatal("unexpected final state")
	}
	t.Logf("4 commits and 4 checkpoints, %d complete reads and %d refused ones while they ran", reads, refused)
}
