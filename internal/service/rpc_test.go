package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/protocol"
)

// Replay the independent checked-in example. Only opaque IDs differ. The
// extra hello flag in the example demonstrates optional extensions.
func TestOrcaTranscript(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a)
	c := f.dial(t)
	fixture, err := os.ReadFile("../../protocol/v1/examples/orca.jsonl")
	check(t, err)
	view, err := f.a.Snapshot(t.Context())
	check(t, err)
	cursor, next, sub := view.Cursor, "", ""
	for i, line := range strings.Split(strings.TrimSpace(string(fixture)), "\n") {
		if i == 6 {
			check(t, commit(t.Context(), f.a, 1))
			updated, err := f.a.Snapshot(t.Context())
			check(t, err)
			next = updated.Cursor
		}
		line = strings.NewReplacer("wt_alpha", f.a.ID(), `"c0"`, fmt.Sprintf("%q", cursor), `"c1"`, fmt.Sprintf("%q", next)).Replace(line)
		want := decode([]byte(line))
		if want.str("method") != "" && want.str("method") != "monitor.changed" {
			check(t, protocol.WriteFrame(c, []byte(strings.ReplaceAll(line, `"s1"`, fmt.Sprintf("%q", sub)))))
			continue
		}
		got := read(t, c)
		if i == 1 {
			line = strings.Replace(line, `,"extensions":{"v2.optional":true}`, "", 1)
		}
		if i == 5 {
			sub = decode(got["result"]).str("subscription_id")
		}
		line = strings.ReplaceAll(line, `"s1"`, fmt.Sprintf("%q", sub))
		raw, err := json.Marshal(got)
		check(t, err)
		var a, b any
		check(t, json.Unmarshal([]byte(line), &a))
		check(t, json.Unmarshal(raw, &b))
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("line %d: got %s, want %s", i+1, raw, line)
		}
	}
	if f.src.active.Load() != 0 {
		t.Fatal("unsubscribe leaked a watch")
	}
}

func TestVersionRequestsAndScope(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a)
	c := f.dial(t)
	wantFault(t, rpc(t, c, "snapshot", map[string]any{"worktree_id": f.a.ID()}), invalidRequest)
	wantFault(t, rpc(t, c, "hello", map[string]any{"major": 2, "minor": 0}), unsupportedVersion)
	expectClosed(t, c)
	c = f.hello(t)
	for _, tc := range []struct {
		method string
		params map[string]any
		want   *fault
	}{
		{"snapshot", map[string]any{"worktree_id": f.a.ID(), "path": f.a.Root()}, invalidParams},
		{"snapshot", map[string]any{"WORKTREE_ID": f.a.ID()}, invalidParams},
		{"snapshot", map[string]any{"worktree_id": "/tmp/anything"}, invalidParams},
		{"snapshot", map[string]any{"worktree_id": f.a.ID(), "command": "run"}, invalidParams},
		{"execute", map[string]any{}, unknownMethod},
		{"report", map[string]any{"worktree_id": f.a.ID(), "as_of": "2026-12-27T00:00:00Z", "window": map[string]any{"time_zone": "../etc", "start": "2026-12-10", "end": "2026-12-20"}}, invalidParams},
		{"report", map[string]any{"worktree_id": f.a.ID(), "as_of": "2026-12-27T00:00:00Z", "window": map[string]any{"time_zone": "UTC", "start": "2026-12-20", "end": "2026-12-20"}}, invalidParams},
		{"subscribe", map[string]any{"worktree_id": f.a.ID(), "after": "expired"}, expired},
		{"snapshot", map[string]any{"worktree_id": f.b.ID()}, denied},
	} {
		wantFault(t, rpc(t, c, tc.method, tc.params), tc.want)
	}
	expectClosed(t, c)

	// A second valid grant still cannot replace the first on an existing session.
	check(t, f.srv.Register(t.Context(), f.b))
	if len(f.routes()) != 2 {
		t.Fatal("live registration failed")
	}
	c = f.hello(t)
	snapshot := rpc(t, c, "snapshot", map[string]any{"worktree_id": f.a.ID()})
	cursor := decode(snapshot["result"]).str("cursor")
	wantFault(t, rpc(t, c, "snapshot", map[string]any{"worktree_id": f.b.ID()}), denied)
	wantFault(t, rpc(t, f.hello(t), "subscribe", map[string]any{"worktree_id": f.b.ID(), "after": cursor}), expired)
	sub := subscribe(t, f.hello(t), f.a, cursor)
	wantFault(t, rpc(t, f.hello(t), "unsubscribe", map[string]any{"worktree_id": f.a.ID(), "subscription_id": sub}), denied)
	if f.src.active.Load() != 1 {
		t.Fatal("one client retired someone else's handle")
	}
}

func TestHintCannotAuthorizeAndRetiredCheckout(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a, f.b)
	for path, mode := range map[string]os.FileMode{f.dir: os.ModeDir | 0700, filepath.Join(f.dir, socketName): os.ModeSocket | 0600, filepath.Join(f.dir, routeName): 0600} {
		info, err := os.Lstat(path)
		check(t, err)
		if info.Mode() != mode || !owned(info) {
			t.Fatalf("wrong mode/owner %v", info.Mode())
		}
	}
	a, err := routeFor(f.a)
	check(t, err)
	b, err := routeFor(f.b)
	check(t, err)
	if !reflect.DeepEqual(f.routes(), []route{a, b}) {
		t.Fatal("wrong private routes")
	}
	path := filepath.Join(f.dir, routeName)
	original, err := os.ReadFile(path)
	check(t, err)
	forged := []byte(strings.NewReplacer(a.ID, b.ID, b.ID, a.ID).Replace(string(original)))
	check(t, os.WriteFile(path, forged, 0600))
	before, err := f.b.Snapshot(t.Context())
	check(t, err)
	wantFault(t, rpc(t, f.hello(t), "snapshot", map[string]any{"worktree_id": b.ID}), denied)
	wantFault(t, rpc(t, f.hello(t), "subscribe", map[string]any{"worktree_id": b.ID, "after": before.Cursor}), denied)
	check(t, os.WriteFile(path, original, 0600))
	check(t, os.Rename(a.Root, a.Root+"-moved"))
	check(t, os.MkdirAll(filepath.Join(a.Root, ".pyramid"), 0700))
	wantFault(t, rpc(t, f.hello(t), "snapshot", map[string]any{"worktree_id": a.ID}), denied)
	eventually(t, func() bool { return reflect.DeepEqual(f.routes(), []route{b}) })
	if _, err := f.registry.Resume(t.Context(), a.ID, a.Root); err == nil {
		t.Fatal("stale binding resumed")
	}
	newReg, err := f.registry.Register(t.Context(), store.Project{Root: a.Root, Plain: true, Metadata: ".pyramid"})
	check(t, err)
	if newReg.ID() == a.ID {
		t.Fatal("retired ID was reused")
	}
	check(t, f.srv.Register(t.Context(), newReg))
	var out bytes.Buffer
	check(t, Consume(t.Context(), f.home, b.ID, false, &out))
	if !bytes.Contains(out.Bytes(), []byte(b.ID)) || bytes.Contains(out.Bytes(), []byte(f.home)) {
		t.Fatal("wrong CLI scope")
	}
}

// Nobody sees a checkout while it may not be inspected, not even over an idle
// subscription. Its grant and route outlive that time.
func TestDeniedCheckoutIsUnavailable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	f := newFixture(t)
	f.every = 20 * time.Millisecond
	f.start(t, f.a, f.b)
	routes := f.routes()
	view, err := f.a.Snapshot(t.Context())
	check(t, err)
	scope := map[string]any{"worktree_id": f.a.ID()}
	after := map[string]any{"worktree_id": f.a.ID(), "after": view.Cursor}
	idle := f.hello(t)
	subscribe(t, idle, f.a, view.Cursor)
	root := f.a.Root()
	t.Cleanup(func() { os.Chmod(root, 0700) })
	check(t, os.Chmod(root, 0))
	expectClosed(t, idle)
	c := f.hello(t)
	wantFault(t, rpc(t, c, "snapshot", scope), unavailable)
	wantFault(t, rpc(t, c, "subscribe", after), unavailable)
	check(t, Consume(t.Context(), f.home, f.b.ID(), false, io.Discard))
	check(t, os.Chmod(root, 0700))
	subscribe(t, c, f.a, view.Cursor)
	if body := decode(rpc(t, c, "snapshot", scope)["result"]); body.str("cursor") != view.Cursor {
		t.Fatalf("unexpected reading %s", body)
	}
	if !reflect.DeepEqual(routes, f.routes()) {
		t.Fatal("changed the routes")
	}
}

// The metadata and each directory in it count like the checkout itself, also
// for a reply or a hint that was ready before access went away.
func TestDeniedMetadataIsUnavailable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	f := newFixture(t)
	meta := filepath.Join(f.a.Root(), ".pyramid")
	deep := filepath.Join(meta, "history/records")
	check(t, os.MkdirAll(deep, 0700))
	f.start(t, f.a, f.b)
	routes := f.routes()
	scope := map[string]any{"worktree_id": f.a.ID()}
	report := map[string]any{"worktree_id": f.a.ID(), "as_of": "2026-12-27T01:00:00Z", "window": map[string]any{"start": "2026-12-21", "end": "2026-12-28", "time_zone": "UTC"}}
	events := 0
	for _, path := range []string{meta, filepath.Dir(deep)} {
		for _, mode := range []os.FileMode{0, 0300, 0600} {
			view, err := f.a.Snapshot(t.Context())
			check(t, err)
			after := map[string]any{"worktree_id": f.a.ID(), "after": view.Cursor}
			c, idle := f.hello(t), f.hello(t)
			subscribe(t, idle, f.a, view.Cursor)
			t.Cleanup(func() { os.Chmod(path, 0700) })
			check(t, os.Chmod(path, mode))
			for method, params := range map[string]map[string]any{"snapshot": scope, "subscribe": after, "report": report} {
				wantFault(t, rpc(t, c, method, params), unavailable)
			}
			events++
			check(t, commit(t.Context(), f.a, events))
			expectClosed(t, idle)
			check(t, Consume(t.Context(), f.home, f.b.ID(), false, io.Discard))
			check(t, os.Chmod(path, 0700))

			for method, params := range map[string]map[string]any{"snapshot": scope, "report": report} {
				for name, late := range map[string]func(){
					"lasting":           func() { os.Chmod(path, mode) },
					"met by another":    func() { os.Chmod(path, mode); f.a.Readable(context.Background()); os.Chmod(path, 0700) },
					"met by the reader": f.a.Deny,
				} {
					f.src.mu.Lock()
					f.src.late = late
					f.src.mu.Unlock()
					t.Log(name)
					wantFault(t, rpc(t, c, method, params), unavailable)
					check(t, os.Chmod(path, 0700))
				}
			}
			if body := decode(rpc(t, c, "snapshot", scope)["result"]); body.str("worktree_id") != f.a.ID() {
				t.Fatalf("lost the grant: %s", body)
			}
		}
	}
	// Reading does not need permission to write. What lies deeper shows when
	// the source reads it.
	for path, mode := range map[string]os.FileMode{meta: 0500, deep: 0} {
		check(t, os.Chmod(path, mode))
		if body := decode(rpc(t, f.hello(t), "snapshot", scope)["result"]); body.str("worktree_id") != f.a.ID() {
			t.Fatalf("refused a readable project: %s", body)
		}
		check(t, os.Chmod(path, 0700))
	}
	if !reflect.DeepEqual(routes, f.routes()) {
		t.Fatal("changed the routes")
	}
}

func TestRevokePendingDelivery(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a, f.b)
	c := f.hello(t)
	view, err := f.a.Snapshot(t.Context())
	check(t, err)
	subscribe(t, c, f.a, view.Cursor)
	started := f.src.block()
	check(t, commit(t.Context(), f.a, 1))
	waitFor(t, started)
	check(t, f.srv.Revoke(t.Context(), f.a.ID()))
	expectClosed(t, c)
	eventually(t, func() bool { return f.src.active.Load() == 0 })
	if routes := f.routes(); len(routes) != 1 || routes[0].ID != f.b.ID() {
		t.Fatal("revocation did not remove exactly one grant")
	}
	wantFault(t, rpc(t, f.hello(t), "subscribe", map[string]any{"worktree_id": f.a.ID(), "after": view.Cursor}), denied)
	check(t, Consume(t.Context(), f.home, f.b.ID(), false, &bytes.Buffer{}))
	if _, err := f.registry.Resume(t.Context(), f.a.ID(), f.a.Root()); err == nil {
		t.Fatal("revocation was not durable")
	}
}

func waitFor(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("operation timed out")
	}
}

func TestCancellationDuplicateAndQueueLimit(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a)
	snapshot := func(c net.Conn, id string) error {
		return send(c, map[string]any{"method": "monitor.snapshot", "id": id, "params": map[string]any{"worktree_id": f.a.ID()}})
	}
	for _, kind := range []string{"cancel", "duplicate", "overflow"} {
		t.Run(kind, func(t *testing.T) {
			c := f.hello(t)
			started := f.src.block()
			check(t, snapshot(c, "busy"))
			waitFor(t, started)
			switch kind {
			case "cancel":
				check(t, send(c, map[string]any{"method": "monitor.cancel", "params": map[string]any{"request_id": "busy"}}))
				wantFault(t, read(t, c), cancelled)
				check(t, snapshot(c, "next"))
				if read(t, c).str("id") != "next" {
					t.Fatal("late response after cancellation")
				}
				return
			case "duplicate":
				check(t, snapshot(c, "busy"))
				wantFault(t, read(t, c), duplicateID)
			case "overflow":
				for n := 0; n <= queueSize; n++ {
					check(t, snapshot(c, fmt.Sprint(n)))
				}
			}
			expectClosed(t, c)
		})
	}
	check(t, Consume(context.Background(), f.home, f.a.ID(), false, &bytes.Buffer{}))
}
