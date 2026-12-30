//go:build integration

package pyramid

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A synthetic project with an approved model selection. testdata/host.py runs
// the installed Core commands and replaces only the model behind them.
type routed struct {
	*trace
	base, host string
	apply      []string
}

func (p *routed) command(options string, args ...string) *exec.Cmd {
	cfg := p.cfg
	cmd := exec.CommandContext(p.t.Context(), cfg.Python, append([]string{"-E", "-s", "-S", "-B", p.host, filepath.Join(cfg.Runtime, "scripts"), options}, args...)...)
	cmd.Dir = p.base
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + p.base, "PYRAMID_CHECKPOINT_DIR=" + cfg.CheckpointDir,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0", "PYRAMID_USAGE=off"}
	return cmd
}

func (p *routed) core(options string, code int, args ...string) []byte {
	p.t.Helper()
	cmd := p.command(options, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
		p.t.Fatalf("fixture %v: %v\n%s%s", args[:min(2, len(args))], err, stdout.Bytes(), stderr.Bytes())
	}
	return stdout.Bytes()
}

// select returns the arguments that replace the whole selection.
func (p *routed) selection(host string, models ...string) []string {
	p.t.Helper()
	var catalog struct {
		Digest string `json:"catalog_sha256"`
	}
	must(p.t, json.Unmarshal(p.core("{}", 0, "models", "catalog", "--project", p.cfg.Root, "--host", host, "--json"), &catalog))
	args := []string{"models", "reselect", "--project", p.cfg.Root, "--host", host, "--expected-catalog", catalog.Digest,
		"--actor", "owner", "--reason", "synthetic approval"}
	for i, role := range []string{"--plan", "--execute", "--check", "--advise"} {
		args = append(args, role, models[i])
	}
	var preview struct {
		Version int `json:"graph_version"`
		Context struct{ ID string }
		Digest  string `json:"preview_sha256"`
	}
	must(p.t, json.Unmarshal(p.core("{}", 0, append(slices.Clone(args), "--preview", "--json")...), &preview))
	return append(args, "--apply", "--expected-version", fmt.Sprint(preview.Version), "--expected-context", preview.Context.ID,
		"--expected-preview", preview.Digest, "--json")
}

func newRouted(t *testing.T) *routed {
	t.Helper()
	cfg := disposable(t)
	cfg.Runtime, cfg.Python, cfg.CollectUsage = os.Getenv("PYRAMID_TEST_RUNTIME"), os.Getenv("PYRAMID_TEST_PYTHON"), true
	if !canonical(cfg.Runtime) || !filepath.IsAbs(cfg.Python) {
		t.Fatal("provide a trusted PYRAMID_TEST_RUNTIME and PYRAMID_TEST_PYTHON")
	}
	r := &Reader{config: cfg, run: execute}
	words, err := r.help(t.Context(), "models")
	must(t, err)
	if !slices.Contains(words, "reselect") {
		t.Skip("this runtime cannot change the models of a running plan")
	}
	host, err := filepath.Abs("testdata/host.py")
	must(t, err)
	p := &routed{trace: &trace{cfg: cfg, t: t}, base: filepath.Dir(cfg.Root), host: host}
	path := func(name string) string { return filepath.Join(p.base, name) }
	write(t, path("policy.json"), `{"host":"codex","roles":{"plan":"alpha","execute":"beta","check":"gamma","advise":"delta"}}`)
	write(t, path("brief"), "synthetic")
	write(t, path("answer.json"), `{"summary":"synthetic"}`)
	run := []string{"models", "run", "--project", cfg.Root, "--host", "codex", "--input", path("brief"), "--json"}
	p.core(fmt.Sprintf(`{"answer":%q,"turn":["one","plan"]}`, filepath.Join(cfg.Runtime, "assets/example-plan.json")), 0,
		append(slices.Clone(run), "--operation", "plan", "--policy", path("policy.json"), "--output", path("plan.json"))...)
	p.core("{}", 0, "create", "--project", cfg.Root, "--mode", "greenfield", "--actor", "planner", "--plan", path("plan.json"), "--json")
	p.core(fmt.Sprintf(`{"answer":%q,"turn":["one","advise"]}`, path("answer.json")), 0,
		append(slices.Clone(run), "--operation", "advise", "--output", path("advice.json"))...)
	p.apply = p.selection("claude", "one", "two", "three", "four")
	return p
}

func TestInterruptedSelection(t *testing.T) {
	p := newRouted(t)
	meta, saved := filepath.Join(p.cfg.Root, ".pyramid"), filepath.Join(p.base, "saved")
	copyTree := func(from, to string) {
		t.Helper()
		must(t, os.RemoveAll(to))
		if out, err := exec.Command("/bin/cp", "-Rp", from, to).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	first := p.poll(p.reader(), 4)
	if len(first.Usage) != 2 || first.Context.GraphVersion != 1 {
		t.Fatalf("unexpected fixture %+v", first.Context)
	}
	copyTree(meta, saved)
	marker := filepath.Join(meta, selectionMarker)
	// Every file replacement of the published change, in order. The last one
	// commits it, so the repair then completes instead of undoing it.
	for _, boundary := range []string{"reselection.pending", "plan", "marker", "event", "state", "head"} {
		copyTree(saved, meta)
		p.core(fmt.Sprintf(`{"stop":%q}`, boundary), 73, p.apply...)
		before := observe(t, p.base)
		calls := len(p.calls)
		if _, err := bind(t.Context(), p.cfg, p.run); !errors.Is(err, errModels) {
			t.Fatalf("%s: unexpected result %v", boundary, err)
		}
		if len(p.calls) != calls || before != observe(t, p.base) {
			t.Fatalf("%s: queried or changed an interrupted project", boundary)
		}
		// The same query without the guard writes. This is what it prevents.
		fixtureCLI(t, p.cfg, "validate")
		if _, err := os.Lstat(marker); !os.IsNotExist(err) || before == observe(t, p.base) {
			t.Fatalf("%s: the fixture no longer shows a repairing read", boundary)
		}
		view := p.poll(p.reader(), 4)
		completePublication(t, view)
		if want := map[bool]int{true: 2, false: 1}[boundary == "head"]; view.Context.GraphVersion != want || len(view.Usage) != 2 {
			t.Fatalf("%s: repaired to version %d with %d runs", boundary, view.Context.GraphVersion, len(view.Usage))
		}
		if boundary == "head" && view.Observations[1].Type != "pyramid."+reselected {
			t.Fatal("lost the model change")
		}
	}

	// A live writer looks the same on disk, except that it holds the lock.
	copyTree(saved, meta)
	r := p.reader()
	ready, release := filepath.Join(p.base, "ready"), filepath.Join(p.base, "release")
	writer := p.command(fmt.Sprintf(`{"hold":["before-head",%q,%q]}`, ready, release), p.apply...)
	must(t, writer.Start())
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Lstat(ready); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("writer did not start")
		}
	}
	before := observe(t, p.base)
	rejected(t, r, ErrBusy)
	if before != observe(t, p.base) {
		t.Fatal("changed a project under its writer")
	}
	write(t, release, "")
	must(t, writer.Wait())
	if view := p.poll(r, 4); view.Context.GraphVersion != 2 || len(view.Usage) != 2 {
		t.Fatal("lost the completed change")
	}
}

// Core itself writes these receipts. The third run repeats the second one, so
// there are three files of two runs.
func TestReceiptsKeptByCore(t *testing.T) {
	p := newRouted(t)
	script := filepath.Join(p.base, "record.py")
	write(t, script, `import sys
sys.path.insert(0, sys.argv[1])
from pyramid_files import load_json, project_paths
from pyramid_model_receipts import record_run, run_binding
paths = project_paths(sys.argv[2])
plan = load_json(paths["plan"])
node = next(n for n in plan["nodes"] if n["id"] == "RESEARCH-101")
binding = run_binding(plan, "audit", node, "GUARD-PRIVATE", state=load_json(paths["state"]))
for turn in ("first", "second", "second"):
    record_run(paths, binding, {"summary": "equal \u00fc", "checks": []}, {"session": "one", "turn": turn,
        "requested": binding["model"], "effective": binding["model"], "seconds": 0.25}, audited="a" * 64)
`)
	cmd := exec.CommandContext(t.Context(), p.cfg.Python, "-E", "-s", "-S", "-B", script, filepath.Join(p.cfg.Runtime, "scripts"), p.cfg.Root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	kept, err := filepath.Glob(filepath.Join(p.cfg.Root, ".pyramid/model-runs/*.*.json"))
	must(t, err)
	turns := map[string]int{}
	for _, e := range p.poll(p.reader(), 4).Usage {
		if e.Phase == "audit" {
			turns[e.TurnID]++
		}
	}
	if len(kept) != 2 || len(turns) != 2 {
		t.Fatalf("%d kept files, turns %v", len(kept), turns)
	}
	for turn, n := range turns {
		if n != 1 {
			t.Fatalf("counted %s %d times", turn, n)
		}
	}
}

// Core's writers wait for a query. They must neither fail nor lose a commit,
// and a reader must never return a mixture of two publications.
func TestReadsDuringChanges(t *testing.T) {
	p := newRouted(t)
	cfg := p.cfg
	r := p.reader()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		p.core("{}", 0, p.apply...)
		for _, args := range [][]string{
			{"take", "--node", "RESEARCH-101"},
			{"pause", "--node", "RESEARCH-101", "--reason", "hold", "--handoff", filepath.Join(cfg.Runtime, "assets/example-handoff-draft.json")},
			{"resume", "--node", "RESEARCH-101"},
			{"update", "--node", "RESEARCH-101", "--status", "blocked", "--reason", "synthetic"},
		} {
			fixtureCLI(t, cfg, args[0], append(args[1:], "--actor", "fixture")...)
		}
		p.core("{}", 0, p.selection("codex", "alpha", "beta", "gamma", "epsilon")...)
	}()
	reads, refused, version := 0, 0, 0
	for running := true; running; {
		select {
		case <-finished:
			running = false
		default:
		}
		view, err := r.Read(t.Context(), fixedClock)
		if err != nil {
			if err != ErrBusy && err != ErrChanged {
				t.Fatalf("unexpected failure %v", err)
			}
			refused++
			continue
		}
		completePublication(t, view)
		if view.Context.GraphVersion < version {
			t.Fatal("went back to an earlier publication")
		}
		reads, version = reads+1, view.Context.GraphVersion
	}
	view, err := r.Read(t.Context(), fixedClock)
	must(t, err)
	if view.Context.GraphVersion != 7 || len(view.Usage) != 2 || !slices.Equal(view.Current.Holds, []string{"RESEARCH-101"}) {
		t.Fatalf("unexpected final state %+v", view.Context)
	}
	if err := marked(filepath.Join(cfg.Root, ".pyramid")); err != nil {
		t.Fatal(err)
	}
	t.Logf("6 commits, %d complete reads and %d refused ones while they ran", reads, refused)
}

// Core reports a plain copy of a linked worktree as readable. Its Git record
// belongs to the original, so it must not inherit the grant.
func TestLinkedWorktreeCopyAndMove(t *testing.T) {
	cfg := disposable(t)
	cfg.Runtime, cfg.Python = os.Getenv("PYRAMID_TEST_RUNTIME"), os.Getenv("PYRAMID_TEST_PYTHON")
	source := cfg.Root
	cfg.Root = filepath.Join(filepath.Dir(source), "linked")
	gitSetup(t, source, "worktree", "add", "-q", "-b", "linked", cfg.Root)
	fixtureCLI(t, cfg, "create", "--mode", "greenfield", "--actor", "planner", "--plan", filepath.Join(cfg.Runtime, "assets/example-plan.json"))
	log := &trace{cfg: cfg, t: t}
	r := log.reader()
	original := log.poll(r, 4)

	at := func(name string) *trace {
		next := cfg
		next.Root = filepath.Join(filepath.Dir(source), name)
		return &trace{cfg: next, t: t}
	}
	identity := func(c Config) string {
		probe := &Reader{config: c, run: execute}
		if words, err := probe.help(t.Context(), "inspect"); err != nil || !slices.Contains(words, "--identity") {
			return "not available"
		}
		var data struct {
			Status     string
			Identities struct{ Checkout struct{ Registered *bool } }
		}
		raw := fixtureCLI(t, c, "inspect", "--identity")
		must(t, json.Unmarshal(raw, &data))
		if data.Identities.Checkout.Registered == nil {
			t.Fatalf("unexpected identity %s", raw)
		}
		return fmt.Sprintf("%s registered=%t", data.Status, *data.Identities.Checkout.Registered)
	}
	copied := at("copy")
	if out, err := exec.Command("/bin/cp", "-Rp", cfg.Root, copied.cfg.Root).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := bind(t.Context(), copied.cfg, copied.run); err != ErrScope || len(copied.calls)+len(copied.probes) != 0 {
		t.Fatalf("read a copied worktree: %v", err)
	}
	if _, err := Probe(t.Context(), copied.cfg); err != ErrScope {
		t.Fatalf("probed a copied worktree: %v", err)
	}
	if again := log.poll(r, 4); again.Context != original.Context {
		t.Fatal("the copy affected the original")
	}
	moved := at("moved")
	reports := []string{identity(cfg), identity(copied.cfg)}
	gitSetup(t, source, "worktree", "move", cfg.Root, moved.cfg.Root)
	rejected(t, r, ErrScope)
	if view := moved.poll(moved.reader(), 4); view.Context != original.Context {
		t.Fatal("the moved worktree needs only a new binding")
	}
	reports = append(reports, identity(moved.cfg))
	// Git still records the previous place after an ordinary rename.
	renamed := at("renamed")
	must(t, os.Rename(moved.cfg.Root, renamed.cfg.Root))
	if _, err := bind(t.Context(), renamed.cfg, renamed.run); err != ErrScope || len(renamed.calls)+len(renamed.probes) != 0 {
		t.Fatalf("read an unregistered worktree: %v", err)
	}
	reports = append(reports, identity(renamed.cfg))
	if reports[0] != "not available" && !slices.Equal(reports, []string{"verified registered=true", "verified registered=false", "verified registered=true", "verified registered=false"}) {
		t.Fatalf("Core disagrees about the checkouts: %q", reports)
	}
	t.Logf("original, copy, move and rename in Core: %s", strings.Join(reports, ", "))
}
