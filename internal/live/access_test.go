package live

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

// reading waits for one of the wanted freshness. An empty one stands for no
// answer. An attempt can also fail on a busy computer, so ask for another.
func reading(t *testing.T, src service.Source, reg *store.Registration, want string) service.Snapshot {
	t.Helper()
	h := src.(*source).bindings[reg]
	start := time.Now()
	for hinted := start; ; time.Sleep(2 * time.Millisecond) {
		snap, err := src.Snapshot(t.Context(), reg)
		if snap.Freshness == want {
			return snap
		}
		if time.Since(start) > 20*time.Second {
			t.Fatalf("expected %q, got %+v, %v", want, snap, err)
		}
		if time.Since(hinted) > time.Second {
			hinted = time.Now()
			h.Hint()
		}
	}
}

// Without access to something that a read needs, nobody gets a number, a
// report or a hint at repairs, whatever else is wrong with the project. Only a
// complete new reading ends that. The rest of the project does not matter.
func TestDeniedProjectIsNeverShown(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	const marker = ".pyramid/model-runs/reselection.pending.json"
	receipt := ".pyramid/model-runs/" + strings.Repeat("ab", 32) + ".json"
	few := make(chan struct{}, 6) // each starts many processes
	for _, test := range []struct {
		path, trouble, want string
		receipts            bool
	}{
		{path: ".pyramid"}, {path: ".pyramid/events"}, {path: ".pyramid/history"}, {path: ".pyramid/history/records"}, {path: ".pyramid/archives"},
		{path: ".pyramid/project.json"}, {path: ".pyramid/head.json"}, {path: ".pyramid/plan.json"}, {path: ".pyramid/state.json"}, {path: ".pyramid/lock"},
		{path: ".pyramid/events/ev1.json"}, {path: ".pyramid/history/head.json"}, {path: ".pyramid/history/records/one.json"},
		{path: ".pyramid/handoffs/one.json"}, {path: ".pyramid/handoffs/one.md"}, {path: ".pyramid/reports/proof-artifacts/one"},
		{path: "src"}, {path: "../checkpoints"},
		{path: receipt, receipts: true}, {path: receipt, trouble: "interrupted", receipts: true}, {path: receipt, trouble: "busy", receipts: true},
		{path: ".pyramid/plan.json", trouble: "interrupted"}, {path: ".pyramid/history/records", trouble: "interrupted"},
		{path: ".pyramid/plan.json", trouble: "busy"}, {path: ".pyramid/events", trouble: "busy"}, {path: ".pyramid/state.json", trouble: "failing"},
		{path: ".pyramid/graph.json", want: "current"}, {path: ".pyramid/ready.json", want: "current"}, {path: ".pyramid/history/index.json", want: "current"},
		{path: ".pyramid/archives/old/plan.json", want: "current"}, {path: "src/one", want: "current"}, {path: receipt, want: "current"},
		{path: ".pyramid/graph.json", trouble: "failing", want: "stale"}, {path: ".pyramid/graph.json", trouble: "busy", want: "stale"},
		{path: "../runtime/scripts", want: "stale"},
	} {
		t.Run(test.path+" "+test.trouble, func(t *testing.T) {
			t.Parallel()
			few <- struct{}{}
			defer func() { <-few }()
			f := newNative(t)
			f.opts.Receipts = test.receipts
			reg := f.project("a")
			root := reg.Root()
			put(t, filepath.Join(root, ".pyramid/plan.json"), `{"plan_id":"PLAN-001","revision":1,"model_policy":{}}`)
			put(t, filepath.Join(root, receipt), "{}")
			for _, name := range []string{"state.json", "graph.json", "ready.json", "history/head.json", "history/index.json", "history/records/one.json",
				"handoffs/one.json", "handoffs/one.md", "reports/proof-artifacts/one", "archives/old/plan.json"} {
				put(t, filepath.Join(root, ".pyramid", name), "{}")
			}
			put(t, filepath.Join(root, "src/one"), "")
			must(t, os.Mkdir(f.opts.CheckpointDir, 0700))
			src, stop, err := start(t.Context(), []*store.Registration{reg}, f.opts, refresh.Config{PollOnly: true, Interval: time.Hour})
			must(t, err)
			defer stop()
			good := reading(t, src, reg, "current")
			calls := f.calls()
			until := func(want string) service.Snapshot {
				t.Helper()
				src.(*source).bindings[reg].Hint()
				return reading(t, src, reg, want)
			}
			end := func() {}
			switch test.trouble {
			case "interrupted":
				put(t, filepath.Join(root, marker), "{}")
				end = func() { must(t, os.Remove(filepath.Join(root, marker))) }
			case "busy":
				lock, err := os.Open(filepath.Join(root, ".pyramid/lock"))
				must(t, err)
				t.Cleanup(func() { lock.Close() }) // an unused file could be closed early
				must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
				put(t, filepath.Join(root, "tracked"), "edited")
				end = func() { lock.Close() }
			case "failing":
				put(t, filepath.Join(f.opts.Runtime, "replies/validate.exit"), "")
				put(t, filepath.Join(root, "tracked"), "edited")
				end = func() { must(t, os.Remove(filepath.Join(f.opts.Runtime, "replies/validate.exit"))) }
			}
			if test.trouble != "" {
				if snap := until("stale"); snap.Extensions[service.RecoveryRequired] != (test.trouble == "interrupted") {
					t.Fatalf("unexpected flags %+v", snap)
				}
			}
			prior, err := src.Snapshot(t.Context(), reg)
			must(t, err)
			changes, done, err := src.Subscribe(t.Context(), reg, prior.Cursor)
			must(t, err)
			defer done()

			path := filepath.Join(root, test.path)
			info, err := os.Lstat(path)
			must(t, err)
			t.Cleanup(func() { os.Chmod(path, info.Mode()) })
			asked := f.calls()
			must(t, os.Chmod(path, 0))
			until(test.want)
			if test.want != "" {
				// Not a denial, so another look must not change anything.
				looked := func() bool {
					switch {
					case test.want == "current":
						return until("current").Cursor != prior.Cursor
					case test.trouble == "failing":
						return f.calls() > asked
					}
					time.Sleep(300 * time.Millisecond) // it leaves no trace
					return true
				}
				for end := time.Now().Add(20 * time.Second); !looked(); time.Sleep(2 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("did not look again")
					}
				}
				until(test.want)
				return
			}
			week := service.Window{Start: "2026-01-05", End: "2026-01-12", TimeZone: "UTC"}
			for range 3 {
				src.(*source).bindings[reg].Hint()
				_, _, subscribeErr := src.Subscribe(t.Context(), reg, prior.Cursor)
				report, reportErr := src.(service.Reporter).Report(t.Context(), reg, time.Now().UTC(), week)
				snap, err := src.Snapshot(t.Context(), reg)
				for _, err := range []error{err, subscribeErr, reportErr} {
					if !errors.Is(err, store.ErrAccess) && !errors.Is(err, refresh.ErrUnavailable) {
						t.Fatalf("denied project gave %v", err)
					}
				}
				if snap.Metrics != nil || snap.Extensions != nil || report.Metrics != nil {
					t.Fatalf("denied project gave %+v and %+v", snap, report)
				}
			}
			for timeout := time.After(10 * time.Second); changes != nil; {
				select {
				case _, ok := <-changes:
					if !ok {
						changes = nil
					}
				case <-timeout:
					t.Fatal("kept a subscription to a denied project")
				}
			}
			// Count while access is still denied. A pending refresh may complete
			// as soon as permissions and the other prerequisites are restored.
			asked = f.calls()
			if test.trouble != "failing" && test.trouble != "" && asked != calls {
				t.Fatal("queried a project that was not ready")
			}
			must(t, os.Chmod(path, info.Mode()))
			end()
			if snap := until("current"); snap.Extensions != nil || snap.Cursor == prior.Cursor || !snap.AsOf.After(good.AsOf) || f.calls() < asked+4 {
				t.Fatalf("no new reading: %+v after %d queries", snap, f.calls()-asked)
			}
		})
	}
}

// The atomic reply does not say why it is unavailable. Only its lock file tells
// a denied project from one that is busy or was never locked.
func TestDeniedLockOfSnapshotRuntime(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	o := newObserved(t, "cov-05-audit-passed", nil)
	lock := filepath.Join(o.reg.Root(), ".pyramid/lock")
	t.Cleanup(func() { os.Chmod(lock, 0600) })
	good := reading(t, o.src, o.reg, "current")
	must(t, os.Chmod(lock, 0))
	o.src.bindings[o.reg].Hint()
	reading(t, o.src, o.reg, "")
	must(t, os.Chmod(lock, 0600))
	o.src.bindings[o.reg].Hint()
	if snap := reading(t, o.src, o.reg, "current"); snap.Cursor == good.Cursor || !snap.AsOf.After(good.AsOf) {
		t.Fatalf("no new reading: %+v", snap)
	}
	// It does not matter that the project was damaged before.
	head := filepath.Join(o.reg.Root(), ".pyramid/head.json")
	whole, err := os.ReadFile(head)
	must(t, err)
	must(t, os.WriteFile(head, []byte("{"), 0600))
	o.src.bindings[o.reg].Hint()
	reading(t, o.src, o.reg, "stale")
	must(t, os.Chmod(lock, 0))
	o.src.bindings[o.reg].Hint()
	reading(t, o.src, o.reg, "")
	must(t, os.Chmod(lock, 0600))
	must(t, os.WriteFile(head, whole, 0600))
	o.src.bindings[o.reg].Hint()
	reading(t, o.src, o.reg, "current")
	// A project whose lock file is gone is not a denied one.
	must(t, os.Remove(lock))
	if snap, _ := o.next(); snap.Freshness != "stale" {
		t.Fatalf("a missing lock file gave %+v", snap)
	}
}

// A query can take a while. Whoever waits for news meanwhile must not have to
// wait for its end to learn that somebody was denied.
func TestDenialDuringARead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	f := newNative(t)
	reg := f.project("a")
	runtime, events := f.opts.Runtime, filepath.Join(reg.Root(), ".pyramid/events")
	src, stop, err := start(t.Context(), []*store.Registration{reg}, f.opts, refresh.Config{Interval: time.Hour})
	must(t, err)
	defer stop()
	good := reading(t, src, reg, "current")
	changes, done, err := src.Subscribe(t.Context(), reg, good.Cursor)
	must(t, err)
	defer done()

	hold := filepath.Join(runtime, "hold")
	put(t, hold, "")
	t.Cleanup(func() { os.Remove(hold) })
	put(t, filepath.Join(runtime, "replies/validate.hook"), `: > "$HOME/held"; while [ -e "$HOME/hold" ]; do /bin/sleep .01; done`)
	put(t, filepath.Join(reg.Root(), "tracked"), "edited")
	src.(*source).bindings[reg].Hint()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(filepath.Join(runtime, "held")); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no query to hold")
		}
	}
	t.Cleanup(func() { os.Chmod(events, 0700) })
	must(t, os.Chmod(events, 0))
	if err := reg.Readable(t.Context()); !errors.Is(err, store.ErrAccess) {
		t.Fatalf("denied project gave %v", err)
	}
	select {
	case <-changes:
	case <-time.After(3 * time.Second):
		t.Fatal("waited for the query to end")
	}
	must(t, os.Chmod(events, 0700))
	must(t, os.Remove(hold))
	if snap := reading(t, src, reg, "current"); snap.Cursor == good.Cursor || !snap.AsOf.After(good.AsOf) {
		t.Fatalf("published the late reply: %+v", snap)
	}
}

// Access can be gone just while a command runs and be back before it ends. The
// command then fails or answers like any other. Nobody may get that answer or
// the reading of before, and the next attempt asks everything again. If the
// place was also written, only the report of Core tells of the denial. If Core
// has not noticed it, the failure must be about just that place.
func TestDenialWithinACommand(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	series := []string{"validate", "status", "continuation", "frontier"}
	for _, command := range []string{"validate", "frontier", "snapshot"} {
		for _, end := range []string{"", "exit 1", "report", "unsure"} {
			t.Run(command+" "+end, func(t *testing.T) {
				t.Parallel()
				var f *nativeFixture
				var reg *store.Registration
				var src *source
				full := series
				if command == "snapshot" {
					o := newObserved(t, "cov-05-audit-passed", nil)
					f, reg, src, full = o.nativeFixture, o.reg, o.src, []string{"snapshot"}
				} else {
					f = newNative(t)
					reg = f.project("a")
					opened, stop, err := start(t.Context(), []*store.Registration{reg}, f.opts, refresh.Config{PollOnly: true, Interval: time.Hour})
					must(t, err)
					defer stop()
					src = opened.(*source)
				}
				root := reg.Root()
				put(t, filepath.Join(root, "src/one"), "")
				put(t, filepath.Join(root, ".pyramid/state.json"), "{}")
				names := []string{".", ".git", ".git/config", ".git/objects", ".git/refs/heads", ".pyramid", ".pyramid/events", ".pyramid/state.json", "src"}
				doubt := map[string]string{
					"validate": `'{"valid":false,"errors":["head event is missing: EVENT-1"]}'; exit 1`,
					"frontier": `'{"ok":false,"error":"Project validation failed:\n- head event is missing: EVENT-1"}'; exit 2`,
					"snapshot": `'{"schema":"pyramid-snapshot-v1","state":"retry","reason":"unavailable","capabilities":{"snapshot":true}}'; exit 2`,
				}[command]
				if end == "unsure" && command == "snapshot" {
					names = []string{".pyramid/events", ".pyramid/state.json", ".pyramid/head.json", ".pyramid/lock"}
				} else if end == "unsure" {
					names = []string{".pyramid/events", ".pyramid/events/EVENT-1.json"}
					put(t, filepath.Join(root, ".pyramid/events/EVENT-1.json"), `{"schema":"pyramid-event-v1","id":"EVENT-1"}`)
				}
				ready := time.Now()
				log := func() []string {
					data, err := os.ReadFile(filepath.Join(f.home, "calls"))
					must(t, err)
					return strings.Fields(strings.ReplaceAll(string(data), root, ""))
				}
				for _, name := range names {
					src.bindings[reg].Hint()
					good := reading(t, src, reg, "current")
					for ; !good.AsOf.After(ready); good = reading(t, src, reg, "current") {
						if time.Since(ready) > 20*time.Second {
							t.Fatal("no reading of the whole project")
						}
						time.Sleep(time.Millisecond) // the next one runs already
					}
					asked, denials := log(), reg.Denials()
					path := filepath.Join(root, name)
					info, err := os.Lstat(path)
					must(t, err)
					hook, write, last := filepath.Join(f.opts.Runtime, "replies", command+".hook"), "", end
					if end == "report" || end == "unsure" {
						write, last = "printf ' ' >> '"+path+"';", "printf '%s\\n' 'Traceback (most recent call last):' '  File \"pyramid.py\", line 1, in <module>' \"PermissionError: [Errno 13] Permission denied: '"+path+"'\" >&2; exit 1"
						if end == "unsure" {
							last = "printf '%s' " + doubt
						}
						if info.IsDir() {
							write = ": > '" + path + "/temporary'; /bin/rm '" + path + "/temporary';"
						}
					}
					// The reader can stop the command before the permission is back.
					put(t, hook+".new", fmt.Sprintf("set -m\n{ /bin/chmod 0 '%s'; /bin/chmod %o '%s'; %s : > \"$HOME/over\"; } &\nwait\n%s\n", path, info.Mode().Perm(), path, write, last))
					must(t, os.Rename(hook+".new", hook))
					put(t, filepath.Join(root, "tracked"), name)
					src.bindings[reg].Hint()
					over, lost := filepath.Join(f.opts.Runtime, "over"), false
					var once sync.Once
					for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
						if time.Now().After(deadline) {
							t.Fatalf("%s: no reading", name)
						}
						if _, err := os.Lstat(over); err != nil {
							continue // a client that is denied itself is another matter
						}
						once.Do(src.bindings[reg].Hint)
						snap, err := src.Snapshot(t.Context(), reg)
						if err == nil && snap.Cursor != good.Cursor && snap.Freshness == "current" {
							break
						}
						lost = lost || err != nil
						if err == nil && (lost || snap.Cursor != good.Cursor) || err != nil && !errors.Is(err, store.ErrAccess) && !errors.Is(err, refresh.ErrUnavailable) {
							t.Fatalf("%s: got %q of %v, %v", name, snap.Freshness, snap.AsOf, err)
						}
					}
					// The first attempt can stop anywhere after that command. Whoever
					// asks between the two waits for the second.
					got := log()[len(asked):]
					first := got[:max(0, len(got)-len(full))]
					if reg.Denials() == denials || !slices.Contains(first, command) || !slices.Equal(first, full[:min(len(first), len(full))]) || !slices.Equal(got[len(first):], full) {
						t.Fatalf("%s: %d denials, asked %q", name, reg.Denials()-denials, got)
					}
					must(t, os.Remove(over))
				}
				if end != "unsure" {
					return
				}
				// The same failure beside another write means what it says.
				good, denials := reading(t, src, reg, "current"), reg.Denials()
				put(t, filepath.Join(f.opts.Runtime, "replies", command+".hook"), ": > '"+root+"/.pyramid/note.txt'\nprintf '%s' "+doubt)
				put(t, filepath.Join(root, "tracked"), "again")
				src.bindings[reg].Hint()
				if snap := reading(t, src, reg, "stale"); !snap.AsOf.Equal(good.AsOf) || reg.Denials() != denials {
					t.Errorf("another write gave %+v after %d denials", snap, reg.Denials()-denials)
				}
				src.bindings[reg].Hint()
				reading(t, src, reg, "current")
			})
		}
	}
}

// Git cannot find a commit in a repository that is out of reach for a moment,
// and Core then says that it has none. A client must not get to see that if the
// repository was also written meanwhile, and nothing else has to happen for the
// right answer to come.
func TestMissingBaselineIsConfirmed(t *testing.T) {
	o := newObserved(t, "chg-01-no-applicable-lines", nil)
	root, replies := o.reg.Root(), filepath.Join(o.opts.Runtime, "replies")
	o.publish("chg-04-baseline-unavailable")
	missing := string(o.replies["chg-04-baseline-unavailable"].Reply)
	put(t, filepath.Join(replies, "missing"), missing)
	// In truth the sources have changed since the last measurement.
	o.answer(strings.ReplaceAll(missing, `"baseline_unavailable"`, `"stale"`), 0)
	if snap, _ := o.next(); snap.Freshness != "current" || snap.Insights.Gate != "stale" {
		t.Fatalf("unexpected first reading %+v", snap)
	}
	for _, name := range []string{".git", ".git/objects", ".git/refs", ".git/refs/heads"} {
		temporary := filepath.Join(root, name, "temporary")
		good, asked := reading(t, o.src, o.reg, "current"), len(o.log())
		put(t, filepath.Join(replies, "snapshot.hook"), ": > '"+temporary+"'; /bin/rm '"+temporary+"'; /bin/cat \"$HOME/replies/missing\"; exit 0\n")
		put(t, filepath.Join(root, "tracked"), name)
		o.src.bindings[o.reg].Hint()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
			snap, err := o.src.Snapshot(t.Context(), o.reg)
			if err != nil {
				t.Fatalf("%s: %v after %q", name, err, o.log()[asked:])
			}
			if snap.Freshness == "current" && snap.Insights.Gate != "stale" || snap.Freshness != "current" && !snap.AsOf.Equal(good.AsOf) {
				t.Fatalf("%s: showed %q with the gate %+v", name, snap.Freshness, snap.Insights)
			}
			if snap.Freshness == "current" && !snap.AsOf.Equal(good.AsOf) {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("%s: no reading after %q", name, o.log()[asked:])
			}
		}
		if got := o.log()[asked:]; !slices.Equal(got, []string{"snapshot", "snapshot"}) {
			t.Errorf("%s: asked %q", name, got)
		}
	}
}

// meanwhile acts once, when the report starts to work on its reading.
type meanwhile struct {
	context.Context
	once sync.Once
	act  func()
}

func (m *meanwhile) Err() error {
	pc, _, _, _ := runtime.Caller(1)
	if strings.Contains(runtime.FuncForPC(pc).Name(), "internal/weekly") {
		m.once.Do(m.act)
	}
	return m.Context.Err()
}

// A report whose reading was replaced on the way asks for another try. One
// whose reading was withdrawn has nothing to try again with.
func TestReportLosesItsReading(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	for name, want := range map[string]error{"edited": store.ErrCursor, "denied": refresh.ErrUnavailable} {
		t.Run(name, func(t *testing.T) {
			f := newNative(t)
			reg := f.project("a")
			plan := filepath.Join(reg.Root(), ".pyramid/plan.json")
			put(t, plan, "{}")
			t.Cleanup(func() { os.Chmod(plan, 0600) })
			src, stop, err := start(t.Context(), []*store.Registration{reg}, f.opts, refresh.Config{PollOnly: true, Interval: time.Hour})
			must(t, err)
			defer stop()
			h := src.(*source).bindings[reg]
			reading(t, src, reg, "current")
			first, err := h.Snapshot(t.Context())
			must(t, err)
			ctx := &meanwhile{Context: t.Context(), act: func() {
				if name == "denied" {
					must(t, os.Chmod(plan, 0))
				} else {
					put(t, plan, "{ }")
				}
				h.Hint()
				select {
				case <-first.Changed:
				case <-time.After(10 * time.Second):
					t.Error("kept the reading")
				}
			}}
			out, err := src.(service.Reporter).Report(ctx, reg, time.Now().UTC(), service.Window{Start: "2026-01-05", End: "2026-01-12", TimeZone: "UTC"})
			if !errors.Is(err, want) || out.Metrics != nil {
				t.Fatalf("expected %v, got %+v, %v", want, out, err)
			}
		})
	}
}
