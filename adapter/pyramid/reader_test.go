package pyramid

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDeterministicReplay(t *testing.T) {
	t.Setenv("PRIVATE_TEST", "PRIVATE")
	log := synthetic(t, disposable(t))
	before := recordedState(t, log.cfg)
	r := log.reader()
	first := log.poll(r, 5)
	second := log.poll(r, 5)
	if before != recordedState(t, log.cfg) || !reflect.DeepEqual(first, second) {
		t.Fatal("replay changed input or result")
	}
	if first.Atomic || first.Coverage != nil || first.Proofs != nil || first.Activity != nil || len(first.Omitted) != 0 || first.Current.ClosureReady || *first.Current.Focus != (AuditReadiness{"GATE-1", false}) ||
		!slices.Equal(first.RecordedGates, []Gate{{"GATE-1", "passed"}}) || !slices.Equal(first.Current.Parallel[0], []string{"A", "B"}) ||
		!slices.Equal(first.Continuations, []Continuation{{"TASK-1", "paused", true, true, "unknown"}}) {
		t.Fatal("current readiness or historical record mismatch")
	}
	if len(first.Observations) != 3 {
		t.Fatalf("expected three independent source events")
	}
	for i, want := range []Evidence{{"GATE-1", "audit", "failed"}, {"GATE-1", "audit", "passed"}, {"TASK-1", "execute", ""}} {
		e := first.Observations[i]
		if e.Data != want || e.Pyramid.GraphVersion != i+1 || e.WorktreeID != "wt_alpha" || e.ObservedAt != fixedClock {
			t.Errorf("history entry %d differs", i)
		}
	}
	raw, err := json.Marshal(first.Observations[1])
	must(t, err)
	const expected = `{"schema":"monitor-observation-v1","worktree_id":"wt_alpha","source":"pyramid.core","id":"ev2","type":"pyramid.audit.pass","time":"2026-12-22T00:00:00Z","observed_at":"2026-12-27T00:00:01Z","freshness":"current","provenance":{"adapter":"pyramid","basis":"published"},"data":{"subject":"GATE-1","phase":"audit","outcome":"passed"},"pyramid":{"plan_id":"PLAN-001","plan_revision":1,"graph_version":2,"context_id":"CTX-CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"}}`
	if string(raw) != expected {
		t.Errorf("observation mismatch: %s", raw)
	}
	write(t, filepath.Join(log.cfg.Root, "tracked"), "after\n")
	if changed := log.poll(r, 5); !reflect.DeepEqual(first, changed) {
		t.Fatal("source edit must not confirm a saved handoff")
	}
}

// A model change is one more graph version. Leaving it out would look like a
// lost publication and break intervals that continue across it.
func TestReselectedModels(t *testing.T) {
	cfg := disposable(t)
	log := synthetic54(t, cfg)
	path := filepath.Join(cfg.Root, ".pyramid/events/ev2.json")
	const before = `{"model_policy_sha256":"` + policyDigest + `","host":"codex","roles":{"check":"review"}}`
	content, err := os.ReadFile(path)
	must(t, err)
	changed := strings.NewReplacer("audit.pass", reselected, `"GATE-1"`, `"INTENT-1"`, `{"token":"PRIVATE"}`, before).Replace(string(content))
	write(t, path, changed)
	view := log.poll(log.reader(), 5)
	if len(view.Observations) != 3 || view.Observations[1].Type != "pyramid."+reselected || view.Observations[1].Data != (Evidence{Subject: "INTENT-1", Phase: "plan"}) {
		t.Fatalf("lost the change: %+v", view.Observations)
	}
	if raw, err := json.Marshal(view); err != nil || strings.Contains(string(raw), policyDigest) || strings.Contains(string(raw), "review") {
		t.Fatal("selection in the snapshot", err)
	}
	r := log.reader()
	p, err := r.inspect(t.Context())
	must(t, err)
	_, earlier, err := r.events(t.Context(), p, fixedClock)
	must(t, err)
	if want := []routingPolicy{{"PLAN-001", policyDigest, "codex", map[string]string{"check": "review"}, nil}}; !reflect.DeepEqual(earlier, want) {
		t.Fatalf("unexpected selections %+v", earlier)
	}
	for text, want := range map[string]error{`null`: nil, `{"model_policy_sha256":"short"}`: nil, `"text"`: ErrInvalid} {
		write(t, path, strings.Replace(changed, before, text, 1))
		if _, got, err := r.events(t.Context(), p, fixedClock); err != want || len(got) != 0 {
			t.Fatalf("%s: %v %v", text, got, err)
		}
	}
}

func TestMismatchedReplies(t *testing.T) {
	c := Context{"PLAN-001", 2, 3, "CTX-" + strings.Repeat("B", 32)}
	for _, test := range []struct{ name, query, old, new string }{
		{"validate-plan", "validate", "PLAN-001", "OTHER"},
		{"status-revision", "inspect --status --full", `"revision":2`, `"revision":1`},
		{"focus-context", "inspect --status --full", `"ready":false,"context":` + native, `"ready":false,"context":{}`},
		{"checkpoint-graph", "inspect --continuation", `"graph_version":3`, `"graph_version":4`},
		{"reference-only", "inspect --continuation", "reference_only", "claim"},
		{"frontier-context", "inspect --parallel-ready --max-agents 3", "CTX-B", "CTX-D"},
		{"batch", "inspect --parallel-ready --max-agents 3", `"task":"A"`, `"task":"B"`},
		{"frontier-repeated-revision", "inspect --parallel-ready --max-agents 3", `"revision":2`, `"revision":3`},
		{"duplicate", "validate", `"plan_revision":2`, `"plan_revision":1,"plan_\u0072evision":2`},
		{"duplicate-case", "validate", `"plan_revision":2`, `"PLAN_REVISION":1,"plan_revision":2`},
		{"unknown-status", "inspect --status --full", "pyramid-status-v1", "pyramid-status-v2"},
		{"untrusted-text", "inspect --status --full", "GATE-1", "/tmp/PRIVATE"},
		{"incomplete", "inspect --status --full", `"omitted":{}`, `"omitted":{"paused":1}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := project(c, func(dst any, flags ...string) error {
				name := "validate"
				if len(flags) > 0 {
					name = "inspect " + strings.Join(flags, " ")
				}
				data := replay(name)
				if name == test.query {
					data = strings.Replace(data, test.old, test.new, 1)
				}
				return decode([]byte(data), dst)
			})
			if err == nil || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("accepted mixed or unsafe response")
			}
		})
	}
}

func checkpointFile(cfg Config) string {
	encoded := fmt.Sprintf(`["%s","PLAN-001","2026-12-20T00:00:00Z"]`, cfg.Root)
	return filepath.Join(cfg.CheckpointDir, fmt.Sprintf("%x", sha256.Sum256([]byte(encoded))), "task.head")
}

func redirect(t *testing.T, path string) {
	t.Helper()
	moved := filepath.Join(filepath.Dir(filepath.Dir(path)), "redirected")
	must(t, os.Rename(path, moved))
	must(t, os.Symlink(moved, path))
}

func TestDelayedReply(t *testing.T) {
	for _, kind := range []struct {
		name, extra, last string
		calls             int
	}{{"separate", "", "inspect --parallel-ready --max-agents 3", 4}, {"atomic", "--snapshot", atomic, 1}} {
		t.Run(kind.name, func(t *testing.T) { delayedReply(t, kind.extra, kind.last, kind.calls) })
	}
}

func delayedReply(t *testing.T, extra, last string, calls int) {
	for _, test := range []struct {
		name   string
		change func(*testing.T, Config)
		want   error
	}{
		{"replace-plan", func(t *testing.T, c Config) {
			write(t, filepath.Join(c.Root, ".pyramid", "project.json"), `{"schema":"pyramid-project-v1","format_version":3,"plan_id":"PLAN-001","created_at":"2026-12-21T00:00:00Z"}`)
		}, ErrChanged},
		{"same-size-checkpoint", func(t *testing.T, c Config) { write(t, checkpointFile(c), "two") }, ErrChanged},
		{"switch-branch", func(t *testing.T, c Config) { gitSetup(t, c.Root, "switch", "-qc", "other") }, ErrChanged},
		{"switch-back", func(t *testing.T, c Config) {
			gitSetup(t, c.Root, "switch", "-qc", "other")
			gitSetup(t, c.Root, "switch", "-q", "main")
		}, ErrChanged},
		{"redirect-after-selection", func(t *testing.T, c Config) { redirect(t, filepath.Join(c.Root, ".pyramid")) }, ErrScope},
		{"replace-runtime", func(t *testing.T, c Config) {
			write(t, filepath.Join(c.Runtime, "scripts", "pyramid.py"), "# changed\n")
		}, ErrChanged},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := disposable(t)
			log := synthetic(t, cfg)
			log.extra = extra
			write(t, checkpointFile(cfg), "one")
			pending, release := make(chan struct{}), make(chan struct{})
			log.respond = func(name string) string {
				if name == last {
					close(pending)
					<-release
				}
				if name == atomic {
					return reply
				}
				return replay(name)
			}
			r := log.reader()
			var result Snapshot
			done := make(chan error, 1)
			go func() { var err error; result, err = r.Read(t.Context(), fixedClock); done <- err }()
			select {
			case <-pending:
			case err := <-done:
				t.Fatalf("failed before delayed reply: %v", err)
			case <-time.After(10 * time.Second):
				t.Fatal("no query")
			}
			test.change(t, cfg)
			after := recordedAfterChange(t, cfg, test.want)
			close(release)
			if err := <-done; err != test.want || !reflect.DeepEqual(result, Snapshot{}) {
				t.Errorf("stale poll returned %v", err)
			}
			if len(log.calls) != calls || recordedAfterChange(t, cfg, test.want) != after {
				t.Fatal("continued querying or wrote after invalidation")
			}
		})
	}
}

func recordedAfterChange(t *testing.T, cfg Config, want error) [32]byte {
	t.Helper()
	if want == ErrScope {
		sum, err := inventory(t.Context(), filepath.Join(filepath.Dir(cfg.Root), "redirected"))
		must(t, err)
		return sum
	}
	return recordedState(t, cfg)
}

func TestIndependentCheckpointReply(t *testing.T) {
	log := synthetic(t, disposable(t))
	count := 0
	log.respond = func(name string) string {
		if name == "inspect --continuation" {
			count++
			if count == 2 {
				return strings.Replace(replay(name), strings.Repeat("a", 64), strings.Repeat("b", 64), 1)
			}
		}
		return replay(name)
	}
	rejected(t, log.reader(), ErrChanged)
}

func TestWorktreeIsolation(t *testing.T) {
	a := disposable(t)
	b := a
	b.Root, b.WorktreeID = filepath.Join(filepath.Dir(a.Root), "linked"), "wt_beta"
	gitSetup(t, a.Root, "worktree", "add", "-qb", "linked", b.Root)
	left, right := synthetic(t, a), synthetic(t, b)
	l, r := left.reader(), right.reader()
	before := recordedState(t, a)
	var group sync.WaitGroup
	for _, reader := range []*Reader{l, r, l, r} {
		group.Go(func() {
			got, err := reader.Read(t.Context(), fixedClock)
			if err != nil || got.WorktreeID != reader.config.WorktreeID || len(got.Observations) != 3 || got.Observations[0].WorktreeID != got.WorktreeID {
				t.Errorf("mixed worktree scope: %v", err)
			}
		})
	}
	group.Wait()
	if recordedState(t, a) != before {
		t.Fatal("concurrent read wrote to a worktree")
	}
	// A nested folder cannot inherit its parent's plan or Git identity.
	nested := a
	nested.Root = filepath.Join(a.Root, "child")
	must(t, os.Mkdir(nested.Root, 0700))
	if _, err := Bind(t.Context(), nested); err != ErrScope {
		t.Fatalf("parent checkout accepted: %v", err)
	}
	// A copied .git pointer cannot borrow the linked worktree's authority.
	marker, err := os.ReadFile(filepath.Join(b.Root, ".git"))
	must(t, err)
	write(t, filepath.Join(nested.Root, ".git"), string(marker))
	if _, err := Bind(t.Context(), nested); err != ErrScope {
		t.Fatalf("copied Git pointer accepted: %v", err)
	}
}

func TestProcessBounds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	if _, err := execute(ctx, exec.CommandContext(ctx, "/bin/sleep", "10")); err != context.DeadlineExceeded {
		t.Errorf("timeout: %v", err)
	}
	if out, err := execute(t.Context(), exec.Command("/bin/sh", "-c", "(/bin/sleep .5; echo late) &")); err != nil || string(out) != "late\n" {
		t.Errorf("late output: %q, %v", out, err)
	}
	if _, err := execute(t.Context(), exec.Command("/bin/sh", "-c", "/bin/sleep 5 &")); err != context.DeadlineExceeded {
		t.Errorf("output held back: %v", err)
	}
	if _, err := execute(t.Context(), exec.Command("/usr/bin/yes", "PRIVATE")); err != ErrLimit {
		t.Errorf("output: %v", err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	cancel()
	if _, err := execute(ctx, exec.CommandContext(ctx, "/usr/bin/true")); err != context.Canceled {
		t.Errorf("cancellation: %v", err)
	}
}

func TestReclaimedLeaseIsExecutionEvidence(t *testing.T) {
	data, ok := (event{Type: "task.reclaimed-expired", Node: "T1"}).evidence()
	if !ok || data != (Evidence{Subject: "T1", Phase: "execute"}) {
		t.Fatal("lost lease transition")
	}
}

func TestUnsupportedPublicationDoesNotImplyEmptyHistory(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	r := Reader{config: Config{Root: root, WorktreeID: "tree"}}
	p := publication{
		binding: binding{plan: "PLAN-001"}, event: "ev1",
		context: Context{PlanID: "PLAN-001", PlanRevision: 1, GraphVersion: 1, ContextID: "CTX-" + strings.Repeat("B", 32)},
	}
	write(t, filepath.Join(root, ".pyramid", "events", "ev1.json"), `{"schema":"pyramid-event-v1","id":"ev1","type":"future.kind","at":"2026-12-20T00:00:00Z","plan_id":"PLAN-001","plan_revision":1,"graph_version":1,"context_id":"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"}`)
	events, _, err := r.events(t.Context(), p, fixedClock)
	must(t, err)
	if events != nil {
		t.Fatal("all event kinds unsupported but history marked available")
	}
}
