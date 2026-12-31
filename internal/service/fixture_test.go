package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/protocol"
	"github.com/KMerdan/pyramid-monitor/protocol/insights"
)

// Derive the hand-calculated protocol fixture from real store publications.
type testSource struct {
	details *insights.Details
	flags   map[string]bool
	stale   atomic.Bool
	active  atomic.Int32
	mu      sync.Mutex
	gate    chan struct{}
	late    func() // runs once after a result is ready
	hints   chan chan struct{}
}

func (s *testSource) block() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = make(chan struct{})
	return s.gate
}

func (s *testSource) Snapshot(ctx context.Context, r *store.Registration) (Snapshot, error) {
	s.mu.Lock()
	gate, late := s.gate, s.late
	s.gate, s.late = nil, nil
	s.mu.Unlock()
	if late != nil {
		defer late()
	}
	if gate != nil {
		close(gate)
		<-ctx.Done()
		return Snapshot{}, ctx.Err()
	}
	view, err := r.Snapshot(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	count, zero, measured := uint64(view.Events), uint64(0), uint64(140)
	freshness := "current"
	if s.stale.Load() {
		freshness = "stale"
	}
	return Snapshot{Insights: s.details, Extensions: s.flags, Cursor: view.Cursor, AsOf: time.Date(2026, 12, 27, 0, 0, int(count), 0, time.UTC), Freshness: freshness, Metrics: map[string]Metric{
		"implemented": {State: "known", Value: &count}, "failed": {State: "known", Value: &zero},
		"measured_tokens": {State: "partial", Value: &measured, Reason: "incomplete"},
		"coverage":        {State: "unavailable", Reason: "no_evidence"},
	}}, nil
}

func (s *testSource) Report(ctx context.Context, r *store.Registration, asOf time.Time, _ Window) (Snapshot, error) {
	view, err := s.Snapshot(ctx, r)
	view.AsOf = asOf
	return view, err
}

func (s *testSource) Subscribe(ctx context.Context, r *store.Registration, after string) (<-chan struct{}, func(), error) {
	sub, err := r.Subscribe(ctx, after)
	if err != nil {
		return nil, nil, err
	}
	s.active.Add(1)
	stream := sub.Changed
	if s.hints != nil {
		hints := make(chan struct{}, 1)
		s.hints <- hints
		stream = hints
	}
	return stream, func() { sub.Close(); s.active.Add(-1) }, nil
}

type fixture struct {
	provider  Source
	home, dir string
	registry  *store.Store
	a, b      *store.Registration
	src       *testSource
	srv       *Server
	every     time.Duration
	stop      func()
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Keep even macOS test socket paths under 104 bytes.
func shortHome(t *testing.T) string {
	t.Helper()
	tmp, err := os.MkdirTemp("/tmp", "m6-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(tmp) })
	root, err := filepath.EvalSymlinks(tmp)
	check(t, err)
	return root
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := t.Context()
	f := &fixture{home: shortHome(t), src: &testSource{}}
	var err error
	f.dir, err = Prepare(f.home)
	check(t, err)
	f.registry, err = store.Open(ctx, f.dir)
	check(t, err)
	t.Cleanup(func() { check(t, f.registry.Close()) })
	register := func(name string) *store.Registration {
		root := filepath.Join(f.home, name)
		check(t, os.MkdirAll(filepath.Join(root, ".pyramid"), 0700))
		reg, err := f.registry.Register(ctx, store.Project{Root: root, Plain: true, Metadata: ".pyramid"})
		check(t, err)
		return reg
	}
	f.a, f.b = register("a"), register("b")
	return f
}

func eventually(t *testing.T, condition func() bool) {
	t.Helper()
	end := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(end) {
			t.Fatal("condition not reached before deadline")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *fixture) start(t *testing.T, regs ...*store.Registration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	if f.provider == nil {
		f.provider = f.src
	}
	f.srv = New(f.home, f.registry, f.provider)
	if f.every > 0 {
		f.srv.every = f.every
	}
	for _, r := range regs {
		check(t, f.srv.Register(ctx, r))
	}
	done := make(chan error, 1)
	go func() { done <- f.srv.Serve(ctx) }()
	f.stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			check(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("server did not stop")
		}
	})
	t.Cleanup(f.stop)
	eventually(t, func() bool {
		path := filepath.Join(f.dir, socketName)
		_, err := safeSocket(path)
		return err == nil && len(f.routes()) == len(regs)
	})
	f.srv.mu.Lock() // Serve holds it until the watchers run as well
	defer f.srv.mu.Unlock()
}

func (f *fixture) routes() []route {
	b, err := os.ReadFile(filepath.Join(f.dir, routeName))
	if err != nil {
		return nil
	}
	var data struct {
		Version int
		Routes  []route
	}
	if json.Unmarshal(b, &data) != nil || data.Version != 1 {
		return nil
	}
	return data.Routes
}

func commit(ctx context.Context, r *store.Registration, n int) error {
	prev := ""
	if n > 1 {
		prev = fmt.Sprint(n - 1)
	}
	id := fmt.Sprint(n)
	body := fmt.Sprintf(`{"schema":"monitor-observation-v1","worktree_id":"%s","source":"ci.demo","id":"%s","type":"ci.test.finished","time":"2026-12-27T00:00:00Z","observed_at":"2026-12-27T00:00:01Z","freshness":"current","provenance":{"adapter":"junit","basis":"published"},"data":{"subject":"test7","outcome":"passed"}}`, r.ID(), id)
	added, err := r.Commit(ctx, store.Batch{Source: "ci.demo", After: prev, Next: id, Observations: []json.RawMessage{json.RawMessage(body)}})
	if err != nil {
		return err
	}
	if added.Added != 1 {
		return fmt.Errorf("unexpected publication %+v", added)
	}
	return nil
}

func (f *fixture) dial(t *testing.T) *net.UnixConn {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Net: "unix", Name: filepath.Join(f.dir, socketName)})
	check(t, err)
	t.Cleanup(func() { conn.Close() })
	return conn
}

func (f *fixture) hello(t *testing.T) *net.UnixConn {
	t.Helper()
	conn := f.dial(t)
	msg := rpc(t, conn, "hello", map[string]any{"major": 1, "minor": 123})
	if decode(msg["result"]).str("kind") != "hello" {
		t.Fatalf("handshake failed: %s", msg)
	}
	return conn
}

func read(t *testing.T, conn net.Conn) object {
	t.Helper()
	check(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	b, err := protocol.ReadFrame(conn)
	check(t, err)
	return decode(b)
}

func rpc(t *testing.T, conn net.Conn, method string, params map[string]any) object {
	t.Helper()
	check(t, send(conn, map[string]any{"id": "r", "method": "monitor." + method, "params": params}))
	out := read(t, conn)
	if out.str("id") != "r" {
		t.Fatalf("wrong correlation %s", out)
	}
	return out
}

func wantFault(t *testing.T, out object, want *fault) {
	t.Helper()
	var got fault
	check(t, json.Unmarshal(out["error"], &got))
	if got != *want || out["result"] != nil {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func expectClosed(t *testing.T, conn net.Conn) {
	t.Helper()
	check(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	data, err := protocol.ReadFrame(conn)
	if timeout, ok := err.(net.Error); err == nil || ok && timeout.Timeout() {
		t.Fatalf("expected disconnect, got %s, %v", data, err)
	}
}

func subscribe(t *testing.T, c net.Conn, r *store.Registration, cursor string) string {
	t.Helper()
	reply := rpc(t, c, "subscribe", map[string]any{"worktree_id": r.ID(), "after": cursor})
	body := decode(reply["result"])
	if body.str("kind") != "subscribed" || body.str("worktree_id") != r.ID() || !key.MatchString(body.str("subscription_id")) {
		t.Fatalf("unexpected subscription result: %s", reply)
	}
	return body.str("subscription_id")
}

func TestNegotiatedSnapshotDetails(t *testing.T) {
	f := newFixture(t)
	f.src.details = &insights.Details{Plan: "PLAN-001"}
	f.start(t, f.a)
	for _, minor := range []int{0, 1, 42} {
		c := f.dial(t)
		hello := rpc(t, c, "hello", map[string]any{"major": 1, "minor": minor})
		if string(decode(hello["result"])["minor"]) != fmt.Sprint(min(minor, 1)) {
			t.Fatal("incorrect minor negotiation")
		}
		reply := rpc(t, c, "snapshot", map[string]any{"worktree_id": f.a.ID()})
		data := decode(reply["result"])
		if data.str("kind") != "snapshot" || (minor == 0) != (data["insights"] == nil) || minor > 0 && decode(data["insights"]).str("plan") != "PLAN-001" {
			t.Fatal("invalid details", data)
		}
		c.Close()
	}
}

// Every released client accepts these flags and ignores unknown ones, also
// beside a current reading. This side therefore has to rule that out.
func TestRecoveryFlagNeedsStaleSnapshot(t *testing.T) {
	f := newFixture(t)
	f.src.flags = map[string]bool{RecoveryRequired: true}
	f.start(t, f.a)
	for _, minor := range []int{0, 1} {
		c := f.dial(t)
		rpc(t, c, "hello", map[string]any{"major": 1, "minor": minor})
		f.src.stale.Store(false)
		wantFault(t, rpc(t, c, "snapshot", map[string]any{"worktree_id": f.a.ID()}), internalError)
		f.src.stale.Store(true)
		reply := decode(rpc(t, c, "snapshot", map[string]any{"worktree_id": f.a.ID()})["result"])
		if string(reply["extensions"]) != `{"core.recovery_required":true}` || reply.str("freshness") != "stale" || reply["insights"] != nil {
			t.Fatalf("unexpected reply %s", reply)
		}
		c.Close()
		if err := Consume(t.Context(), f.home, f.a.ID(), false, io.Discard); err != nil {
			t.Fatal("existing client rejected the flag", err)
		}
	}
	sample := func(freshness string, flags map[string]bool) Snapshot {
		zero := uint64(0)
		return Snapshot{Cursor: "c", AsOf: time.Unix(1, 0), Freshness: freshness, Metrics: map[string]Metric{"x": {State: "known", Value: &zero}}, Extensions: flags}
	}
	many := map[string]bool{}
	for i := range 17 {
		many[fmt.Sprint(i)] = true
	}
	for _, bad := range []Snapshot{sample("unknown", f.src.flags), sample("stale", many), sample("stale", map[string]bool{"/private": true})} {
		if bad.valid() {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if !sample("current", map[string]bool{RecoveryRequired: false, "other": true}).valid() {
		t.Fatal("rejected an unrelated flag")
	}
}

func TestInvalidDetailsNeverReachSocket(t *testing.T) {
	f := newFixture(t)
	f.src.details = &insights.Details{Owner: "private actor name"}
	f.start(t, f.a)
	c := f.dial(t)
	defer c.Close()
	rpc(t, c, "hello", map[string]any{"major": 1, "minor": 1})
	reply := rpc(t, c, "snapshot", map[string]any{"worktree_id": f.a.ID()})
	wantFault(t, reply, internalError)
}
