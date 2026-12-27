package pyramid

import (
	"context"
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

var fixedClock = time.Date(2026, 12, 27, 0, 0, 1, 0, time.UTC)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte(text), 0600))
}

func gitSetup(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture Git setup: %v %s", err, b)
	}
}

func disposable(t *testing.T) Config {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	cfg := Config{WorktreeID: "wt_alpha", Root: filepath.Join(base, "work tree & data"), Python: "/usr/bin/true", Runtime: filepath.Join(base, "installation"), CheckpointDir: filepath.Join(base, "private")}
	write(t, filepath.Join(cfg.Root, "tracked"), "before\n")
	gitSetup(t, cfg.Root, "init", "-q", "--template=", "--initial-branch=main")
	gitSetup(t, cfg.Root, "add", "tracked")
	gitSetup(t, cfg.Root, "commit", "-qm", "synthetic")
	return cfg
}

func recordedState(t *testing.T, cfg Config) [32]byte {
	t.Helper()
	sum, err := inventory(t.Context(), filepath.Dir(cfg.Root))
	must(t, err)
	return sum
}

// Capture every adapter launch, including all Git checks. In the unit suite
// only the Python response is substituted. Integration tests run both tools.
type trace struct {
	cfg     Config
	t       *testing.T
	mu      sync.Mutex
	git     int
	calls   []string
	respond func(string) string
}

func (log *trace) run(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	cfg := log.cfg
	if !slices.Contains(cmd.Env, "PYRAMID_USAGE=off") || !slices.Contains(cmd.Env, "GIT_OPTIONAL_LOCKS=0") ||
		!slices.Contains(cmd.Env, "PYRAMID_CHECKPOINT_DIR="+cfg.CheckpointDir) || !slices.Contains(cmd.Env, "HOME="+cfg.Runtime) {
		log.t.Error("missing read-only environment")
	}
	for _, env := range cmd.Env {
		if strings.HasPrefix(env, "PYTHONPATH=") || strings.HasPrefix(env, "PRIVATE_TEST=") {
			log.t.Error("inherited caller environment")
		}
	}
	if cmd.Path == "/usr/bin/git" {
		log.git++
		if cmd.Dir != cfg.Root || !slices.Equal(cmd.Args[1:], []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-common-dir", "--revs-only", "HEAD"}) {
			return nil, fmt.Errorf("unexpected Git invocation")
		}
		return execute(ctx, cmd)
	}
	python, err := filepath.EvalSymlinks(cfg.Python)
	if err != nil || cmd.Path != python || cmd.Dir != cfg.Runtime || len(cmd.Args) < 10 ||
		!slices.Equal(cmd.Args[1:6], []string{"-E", "-s", "-S", "-B", filepath.Join(cfg.Runtime, "scripts", "pyramid.py")}) ||
		cmd.Args[7] != "--project" || cmd.Args[8] != cfg.Root || cmd.Args[len(cmd.Args)-1] != "--json" {
		return nil, fmt.Errorf("unexpected runtime invocation")
	}
	name := strings.Join(append([]string{cmd.Args[6]}, cmd.Args[9:len(cmd.Args)-1]...), " ")
	log.calls = append(log.calls, name)
	switch name {
	case "validate", "inspect --status --full", "inspect --continuation", "inspect --parallel-ready --max-agents 3":
	default:
		return nil, fmt.Errorf("unexpected query")
	}
	if log.respond != nil {
		return []byte(log.respond(name)), nil
	}
	return execute(ctx, cmd)
}

func (log *trace) poll(r *Reader, expected int) Snapshot {
	t := log.t
	t.Helper()
	before := recordedState(t, log.cfg)
	calls, git := len(log.calls), log.git
	view, err := r.Read(t.Context(), fixedClock)
	must(t, err)
	if got := recordedState(t, log.cfg); before != got {
		t.Fatal("poll modified fixture inventory")
	}
	want := []string{"validate", "inspect --status --full", "inspect --continuation", "inspect --parallel-ready --max-agents 3", "inspect --continuation"}
	if actual := log.calls[calls:]; !slices.Equal(actual, want[:expected]) || log.git-git != expected+2 {
		t.Errorf("unexpected query log %v, Git checks %d", actual, log.git-git)
	}
	encoded, err := json.Marshal(view)
	must(t, err)
	for _, private := range []string{"PRIVATE", "GUARD-", "HANDOFF-", log.cfg.Root, log.cfg.CheckpointDir, strings.Repeat("a", 64), "recommended_first_action"} {
		if strings.Contains(string(encoded), private) {
			t.Fatal("private field in snapshot")
		}
	}
	return view
}

func rejected(t *testing.T, r *Reader, want error) {
	t.Helper()
	got, err := r.Read(t.Context(), fixedClock)
	if err != want || !reflect.DeepEqual(got, Snapshot{}) {
		t.Fatalf("wanted empty result and %v, got %v", want, err)
	}
}

const native = `{"id":"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB","plan_id":"PLAN-001","plan_revision":2,"graph_version":3}`
const common = `"context":` + native + `,"plan_id":"PLAN-001","revision":2,"graph_version":3`

func replay(name string) string {
	switch name {
	case "validate":
		return `{"valid":true,"project_format_version":3,` + common + `}`
	case "inspect --status --full":
		return `{"schema":"pyramid-status-v1",` + common + `,
 "lifecycle":"active","verification_mode":"legacy-unbound","closure_ready":false,
 "ready":["A","B"],"working":[],"paused":["TASK-1"],"blocked":["GATE-1"],
 "progress":{"passed_gates":99},"gates":[{"id":"GATE-1","verification":"passed"}],
 "focus":{"target":"GATE-1","ready":false,"context":` + native + `,"graph_version":3,"audit_guard":"GUARD-PRIVATE"},
 "suggested_batch":{"task_ids":["A","B"]},"omitted":{}}`
	case "inspect --continuation":
		return `{"schema":"pyramid-continuation-v1","authority":"reference_only","context":` + native + `,
 "nodes":[{"node":"TASK-1","execution":"paused","owner":"PRIVATE","handoff_id":"HANDOFF-TASK-1",
 "checkpoint_id":"` + strings.Repeat("a", 64) + `","recommended_first_action":"PRIVATE"}]}`
	case "inspect --parallel-ready --max-agents 3":
		return `{"schema":"pyramid-parallel-frontier-v1",` + common + `,
 "max_agents":3,"groups":[{"task_ids":["A","B"],"tasks":[{"task":"A"},{"task":"B"}]}],
 "serial_tasks":[],"conflicts":[]}`
	}
	panic("unexpected test query")
}

func synthetic(t *testing.T, cfg Config) *trace {
	t.Helper()
	write(t, filepath.Join(cfg.Runtime, ".codex-plugin/plugin.json"), `{"name":"pyramid-task","version":"5.3.0"}`)
	write(t, filepath.Join(cfg.Runtime, "scripts/pyramid.py"), "# test double\n")
	dir := filepath.Join(cfg.Root, ".pyramid")
	write(t, filepath.Join(dir, "project.json"), `{"schema":"pyramid-project-v1","format_version":3,"plan_id":"PLAN-001","created_at":"2026-12-20T00:00:00Z"}`)
	write(t, filepath.Join(dir, "head.json"), `{"schema":"pyramid-head-v1","context":`+native+`,"event":{"id":"ev3"}}`)
	for i, kind := range []string{"audit.fail", "audit.pass", "task.paused"} {
		id := fmt.Sprintf("ev%d", i+1)
		record := fmt.Sprintf(`{"schema":"pyramid-event-v1","id":"%s","type":"%s","node":"%s","at":"2026-12-2%dT00:00:00Z",
   "plan_id":"PLAN-001","plan_revision":%d,"graph_version":%d,"context_id":"CTX-%s",
   "actor":"PRIVATE","before":{"token":"PRIVATE"},"payload":{"session":"PRIVATE"}}`,
			id, kind, []string{"GATE-1", "GATE-1", "TASK-1"}[i], i+1, []int{1, 1, 2}[i], i+1, strings.Repeat([]string{"A", "C", "B"}[i], 32))
		write(t, filepath.Join(dir, "events", id+".json"), record)
	}
	return &trace{cfg: cfg, t: t, respond: replay}
}

func (log *trace) reader() *Reader {
	log.t.Helper()
	r, err := bind(log.t.Context(), log.cfg, log.run)
	must(log.t, err)
	return r
}
