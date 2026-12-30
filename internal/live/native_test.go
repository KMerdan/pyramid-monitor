package live

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/refresh"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// Real processes, a fixed installation of saved replies and no Python. The
// adapter's own suite covers Core itself. A reply with an .exit file fails,
// and one with a .hook file first runs it, as if something else had happened.
// Like Core it fails on a file that it may not open, without telling why.
const interpreter = `#!/bin/sh
case "$7" in
--help) exec /bin/cat "$HOME/replies/$6.help" ;;
esac
case "$6 $9" in
"validate --json") name=validate ;;
"inspect --status") name=status ;;
"inspect --continuation") name=continuation ;;
"inspect --parallel-ready") name=frontier ;;
"inspect --snapshot") name=snapshot ;;
*) exit 2 ;;
esac
echo "$8 $name" >> "$HOME/../calls"
meta=$8/.pyramid
for file in "$meta"/plan.json "$meta"/state.json "$meta"/history/head.json "$meta"/history/records/* "$meta"/handoffs/* "$meta"/reports/*/*; do
  [ ! -e "$file" ] || [ -r "$file" ] || exit 1
done
[ $name != snapshot ] || [ -r "$meta/lock" ] || exit 2
if [ -e "$HOME/replies/$name.hook" ]; then
  /bin/mv "$HOME/replies/$name.hook" "$HOME/hook"
  . "$HOME/hook"
fi
/bin/cat "$HOME/replies/$name"
if [ -e "$HOME/replies/$name.exit" ]; then
  echo "$8 $name" >> "$HOME/../failed"
  exit 2
fi
`

type nativeFixture struct {
	t      *testing.T
	home   string
	db     *store.Store
	opts   Options
	mu     sync.Mutex
	reason []string
}

func put(t *testing.T, path, text string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte(text), 0600))
}

func newNative(t *testing.T) *nativeFixture {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	state := filepath.Join(home, "state")
	must(t, os.Mkdir(state, 0700))
	db, err := store.Open(t.Context(), state)
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	f := &nativeFixture{t: t, home: home, db: db}
	f.opts = Options{Runtime: filepath.Join(home, "runtime"), Python: filepath.Join(home, "python"), CheckpointDir: filepath.Join(home, "checkpoints"),
		Notice: func(_, reason string) { f.mu.Lock(); f.reason = append(f.reason, reason); f.mu.Unlock() }}
	put(t, f.opts.Python, interpreter)
	must(t, os.Chmod(f.opts.Python, 0700))
	put(t, filepath.Join(f.opts.Runtime, ".codex-plugin/plugin.json"), `{"name":"pyramid-task","version":"5.4.0"}`)
	put(t, filepath.Join(f.opts.Runtime, "scripts/pyramid.py"), "")
	const context = `"context":{"id":"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB","plan_id":"PLAN-001","plan_revision":1,"graph_version":1},"plan_id":"PLAN-001","revision":1,"graph_version":1`
	for name, text := range map[string]string{
		"inspect.help": "--project --status --full --continuation --parallel-ready --max-agents --json",
		"models.help":  "{catalog,select,reselect}",
		"validate":     `{"valid":true,"project_format_version":3,` + context + `}`,
		"status": `{"schema":"pyramid-status-v1",` + context + `,"lifecycle":"active","verification_mode":"legacy-unbound","closure_ready":false,
			"ready":["TASK-101"],"working":[],"paused":[],"blocked":[],"gates":[],"holds":[],"omitted":{}}`,
		"continuation": `{"schema":"pyramid-continuation-v1","authority":"reference_only",` + context + `,"nodes":[]}`,
		"frontier":     `{"schema":"pyramid-parallel-frontier-v1",` + context + `,"max_agents":3,"groups":[],"serial_tasks":[{"task":"TASK-101"}],"conflicts":[]}`,
	} {
		put(t, filepath.Join(f.opts.Runtime, "replies", name), text)
	}
	return f
}

func (f *nativeFixture) project(name string) *store.Registration {
	f.t.Helper()
	root := filepath.Join(f.home, name)
	put(f.t, filepath.Join(root, "tracked"), "source")
	cmd := exec.Command("/usr/bin/git", "init", "-q", "--template=", "--initial-branch=main")
	cmd.Dir, cmd.Env = root, []string{"PATH=/usr/bin:/bin", "HOME=" + root, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	must(f.t, cmd.Run())
	meta := filepath.Join(root, ".pyramid")
	const id = `"plan_id":"PLAN-001","plan_revision":1,"graph_version":1`
	put(f.t, filepath.Join(meta, "project.json"), `{"schema":"pyramid-project-v1","format_version":3,"plan_id":"PLAN-001","created_at":"2026-12-20T00:00:00Z"}`)
	put(f.t, filepath.Join(meta, "head.json"), `{"schema":"pyramid-head-v1","context":{"id":"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB",`+id+`},"event":{"id":"ev1"}}`)
	put(f.t, filepath.Join(meta, "events/ev1.json"), `{"schema":"pyramid-event-v1","id":"ev1","type":"plan.created","at":"2026-12-20T00:00:00Z",`+id+`,"context_id":"CTX-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"}`)
	put(f.t, filepath.Join(meta, "lock"), "")
	reg, err := f.db.Register(f.t.Context(), store.Project{Root: root, Metadata: ".pyramid"})
	must(f.t, err)
	return reg
}

func (f *nativeFixture) calls() int {
	data, err := os.ReadFile(filepath.Join(f.home, "calls"))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

func TestInterruptedChangeIsNeverCurrent(t *testing.T) {
	f := newNative(t)
	a, b := f.project("a"), f.project("b")
	lock := filepath.Join(a.Root(), ".pyramid/lock")
	marker := filepath.Join(a.Root(), ".pyramid/model-runs/reselection.pending.json")
	src, stop, err := start(t.Context(), []*store.Registration{a, b}, f.opts, refresh.Config{PollOnly: true, Interval: time.Hour, Notice: f.opts.Notice})
	must(t, err)
	defer stop()
	read := func(r *store.Registration) service.Snapshot {
		t.Helper()
		snap, err := src.Snapshot(t.Context(), r)
		must(t, err)
		if !snap.Valid() {
			t.Fatalf("invalid snapshot %+v", snap)
		}
		return snap
	}
	good, other := read(a), read(b)
	if good.Freshness != "current" || good.Extensions != nil || good.Insights == nil || good.Insights.Task != "TASK-101" || *good.Metrics["ready"].Value != 1 || f.calls() != 8 {
		t.Fatalf("unexpected first reading %+v after %d calls", good, f.calls())
	}
	step := func(want string, flagged bool) service.Snapshot {
		t.Helper()
		prior := read(a)
		changes, done, err := src.Subscribe(t.Context(), a, prior.Cursor)
		must(t, err)
		defer done()
		src.(*source).bindings[a].Hint()
		select {
		case <-changes:
		case <-time.After(10 * time.Second):
			t.Fatal("no notification")
		}
		snap := read(a)
		if snap.Freshness != want || snap.Cursor == prior.Cursor || snap.Extensions[service.RecoveryRequired] != flagged || (snap.Insights == nil) != (want == "stale") {
			t.Fatalf("expected %s %t, got %+v", want, flagged, snap)
		}
		if want == "stale" && (!snap.AsOf.Equal(good.AsOf) || *snap.Metrics["ready"].Value != 1) {
			t.Fatal("relabeled the previous reading")
		}
		if now := read(b); now.Cursor != other.Cursor || now.Extensions != nil {
			t.Fatal("another project changed")
		}
		return snap
	}

	// The writer is still at work. That needs patience, not a repair.
	held, err := os.Open(lock)
	must(t, err)
	must(t, syscall.Flock(int(held.Fd()), syscall.LOCK_EX))
	put(t, marker, "{}")
	step("stale", false)
	held.Close()
	step("stale", true)
	if f.calls() != 8 {
		t.Fatal("queried an interrupted project")
	}
	must(t, os.Remove(marker))
	good = step("current", false)

	// Missing lock and denied access are refusals of their own.
	must(t, os.Remove(lock))
	step("stale", false)
	put(t, marker, "{}")
	put(t, lock, "")
	step("stale", true)
	if os.Geteuid() != 0 {
		// Denied access ends the reading, and with it the flag. Another one
		// has to wait for the end of the change.
		must(t, os.Chmod(filepath.Dir(marker), 0))
		t.Cleanup(func() { os.Chmod(filepath.Dir(marker), 0700) })
		src.(*source).bindings[a].Hint()
		if snap, err := src.Snapshot(t.Context(), a); !errors.Is(err, store.ErrAccess) || snap.Metrics != nil || snap.Extensions != nil {
			t.Fatalf("denied project gave %+v, %v", snap, err)
		}
		must(t, os.Chmod(filepath.Dir(marker), 0700))
		src.(*source).bindings[a].Hint()
		if snap, err := src.Snapshot(t.Context(), a); !errors.Is(err, refresh.ErrUnavailable) || snap.Metrics != nil || snap.Extensions != nil {
			t.Fatalf("interrupted project gave %+v, %v", snap, err)
		}
	}
	// Another plan in the same place starts without the reading or the flag,
	// even if its own change was cut short before it was ever read.
	project := filepath.Join(a.Root(), ".pyramid/project.json")
	text, err := os.ReadFile(project)
	must(t, err)
	put(t, project, strings.Replace(string(text), "2026-12-20", "2026-12-21", 1))
	until := func(want error) (snap service.Snapshot) {
		t.Helper()
		src.(*source).bindings[a].Hint()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if snap, err = src.Snapshot(t.Context(), a); errors.Is(err, want) {
				return snap
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected %v, got %v and %+v", want, err, snap)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if snap := until(refresh.ErrUnavailable); snap.Extensions != nil || snap.Metrics != nil {
		t.Fatalf("explained the previous plan's reading: %+v", snap)
	}
	must(t, os.Remove(marker))
	if snap := until(nil); snap.Freshness != "current" || snap.Extensions != nil || !snap.AsOf.After(good.AsOf) {
		t.Fatalf("unexpected reading of the next plan %+v", snap)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	const repair = "interrupted Pyramid change, run Pyramid Task validate to finish the model change"
	if want := []string{repair, "", "Pyramid project has no lock file, its next change creates one", repair, ""}; !slices.Equal(f.reason, want) {
		t.Fatalf("unexpected notices %q", f.reason)
	}
}

// After a crash the service can start before the owner has repaired anything.
// Then there is no reading to flag, only an unavailable one.
func TestInterruptedBeforeTheFirstRead(t *testing.T) {
	f := newNative(t)
	r := f.project("a")
	marker := filepath.Join(r.Root(), ".pyramid/local-v1/switch.json")
	put(t, marker, "{}")
	src, stop, err := start(t.Context(), []*store.Registration{r}, f.opts, refresh.Config{PollOnly: true, Interval: 20 * time.Millisecond, Notice: f.opts.Notice})
	must(t, err)
	defer stop()
	if snap, err := src.Snapshot(t.Context(), r); !errors.Is(err, refresh.ErrUnavailable) || snap.Extensions != nil {
		t.Fatalf("unexpected result %+v %v", snap, err)
	}
	if f.calls() != 0 {
		t.Fatal("queried an interrupted project")
	}
	must(t, os.Remove(marker))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		snap, err := src.Snapshot(ctx, r)
		if err == nil {
			if snap.Freshness != "current" || snap.Extensions != nil {
				t.Fatalf("unexpected reading %+v", snap)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal("did not recover without a hint", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"interrupted Pyramid change, run Pyramid Task storage recover", ""}; !slices.Equal(f.reason, want) {
		t.Fatalf("unexpected notices %q", f.reason)
	}
}
