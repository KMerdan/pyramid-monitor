package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func temp(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.Chmod(path, 0700))
	return path
}

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(t.Context(), path)
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	return s
}

func plain(t *testing.T) Project {
	t.Helper()
	p := Project{Root: temp(t), Plain: true, Metadata: ".project"}
	must(t, os.Mkdir(filepath.Join(p.Root, p.Metadata), 0700))
	return p
}

func register(t *testing.T, s *Store, p Project) *Registration {
	t.Helper()
	r, err := s.Register(t.Context(), p)
	must(t, err)
	if r == nil || r.ID() == "" || r.Root() != p.Root {
		t.Fatal("registration not bound to the requested root")
	}
	return r
}

func snapshot(t *testing.T, r *Registration) Snapshot {
	t.Helper()
	v, err := r.Snapshot(t.Context())
	must(t, err)
	if v.Cursor == "" {
		t.Fatal("no snapshot cursor")
	}
	return v
}

func wantPosition(t *testing.T, r *Registration, source, want string) {
	t.Helper()
	actual, err := r.Position(t.Context(), source)
	must(t, err)
	if actual != want {
		t.Fatalf("position %q, want %q", actual, want)
	}
}

func examples(t *testing.T, name string) []json.RawMessage {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("..", "..", "protocol", "v1", "examples", name+".jsonl"))
	must(t, err)
	var rows []json.RawMessage
	for row := range bytes.Lines(content) {
		rows = append(rows, bytes.TrimSpace(row))
	}
	return rows
}

func change(row json.RawMessage, pairs ...string) json.RawMessage {
	return json.RawMessage(strings.NewReplacer(pairs...).Replace(string(row)))
}

func observation(t *testing.T, r *Registration) json.RawMessage {
	t.Helper()
	return change(examples(t, "pyramid")[0], "wt_alpha", r.ID())
}

func commit(t *testing.T, r *Registration, batch Batch, want Result) {
	t.Helper()
	got, err := r.Commit(t.Context(), batch)
	must(t, err)
	if got != want {
		t.Fatalf("commit = %+v, want %+v", got, want)
	}
}

func TestTwoWorktreeReplay(t *testing.T) {
	ctx := t.Context()
	s := open(t, temp(t))
	first, second := worktrees(t)
	a, b := register(t, s, first), register(t, s, second)
	git(t, first.Root, "switch", "-c", "other")
	git(t, second.Root, "switch", "main")
	if a.ID() == b.ID() || register(t, s, first).ID() != a.ID() || register(t, s, second).ID() != b.ID() {
		t.Fatal("identity changed with branch, or two linked worktrees merged")
	}
	initialA, initialB := snapshot(t, a), snapshot(t, b)
	if initialA.Cursor == initialB.Cursor || initialA.Events != 0 || initialB.Events != 0 {
		t.Fatal("initial snapshots must be empty and independent")
	}
	row, other := observation(t, a), observation(t, b)
	replay := change(row, "00:00:01Z", "00:00:05Z", "current", "stale", "00:00:00Z", "00:00:00.0Z")
	retry := change(row, "evt18", "evt19", "ref-1", "ref-2")
	batch := Batch{Source: "pyramid.core", Next: "p1", Observations: []json.RawMessage{
		row, replay, retry, change(row, "ref-1", "ref-3"), change(row, "PLAN-001", "PLAN-002"),
		other, json.RawMessage("{"), change(row, "TASK-201", "/private/path"),
	}}
	commit(t, a, batch, Result{Added: 2, Duplicates: 1, Invalid: 3, Conflicts: 2})
	if snapshot(t, b) != initialB {
		t.Fatal("a write changed the other registration")
	}
	commit(t, b, Batch{Source: batch.Source, Next: "p1", Observations: []json.RawMessage{other}}, Result{Added: 1})
	state := snapshot(t, a)
	if state.Events != 2 || state.Invalid != 3 || state.Conflicts != 2 || state.Cursor == initialA.Cursor {
		t.Fatalf("A = %+v", state)
	}
	if got := snapshot(t, b); got.Events != 1 || got.Invalid+got.Conflicts != 0 {
		t.Fatalf("B = %+v", got)
	}
	commit(t, a, batch, Result{Replayed: true})
	if snapshot(t, a) != state {
		t.Fatal("replaying the last receipt changed the cursor or totals")
	}
	commit(t, a, Batch{Source: "ci.demo", Next: "ci-1", Observations: []json.RawMessage{change(row, "pyramid.core", "ci.demo")}}, Result{Added: 1})
	wantPosition(t, a, batch.Source, "p1")
	wantPosition(t, a, "ci.demo", "ci-1")
	wantPosition(t, b, "ci.demo", "")
	for _, tc := range []struct {
		reg  *Registration
		want []string
	}{
		{a, []string{"evt18:ref-1:pyramid.core", "evt19:ref-2:pyramid.core", "evt18:ref-1:ci.demo"}},
		{b, []string{"evt18:ref-1:pyramid.core"}},
	} {
		var got []string
		for seq := int64(0); ; seq++ {
			rows, err := tc.reg.History(ctx, seq, 1)
			must(t, err)
			if len(rows) == 0 {
				break
			}
			var event object
			must(t, json.Unmarshal(rows[0].Body, &event))
			if rows[0].Sequence != seq+1 || event["worktree_id"] != tc.reg.ID() ||
				event["pyramid"].(object)["plan_id"] != "PLAN-001" || event["data"].(object)["subject"] != "TASK-201" {
				t.Fatal("history mixed scope, lost order or overwrote original evidence")
			}
			got = append(got, fmt.Sprintf("%s:%s:%s", event["id"], event["provenance"].(object)["evidence_id"], event["source"]))
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("history = %v, want %v", got, tc.want)
		}
	}
}

func TestProtocolEvidenceBoundary(t *testing.T) {
	for _, row := range examples(t, "ci") {
		var item object
		must(t, json.Unmarshal(row, &item))
		if _, ok := decode(row, text(item["worktree_id"]), "ci.demo"); !ok {
			t.Fatal("valid v1 example rejected")
		}
	}
	for _, row := range examples(t, "invalid-observation") {
		if _, ok := decode(row, "wt_alpha", "ci.demo"); ok {
			t.Fatal("invalid observation accepted")
		}
	}
	row := examples(t, "pyramid")[0]
	for i, bad := range []json.RawMessage{
		change(row, `"id":`, `"\u0069d":"x","id":`),
		change(row, `"id":`, `"ID":`),
		change(row, `"data":{`, `"data":{"output_tokens":9007199254740992,`),
		change(row, `"data":{`, `"data":{"input_tokens":null,`),
		change(row, `"pyramid":`, `"extensions":{"counter":"yes"},"pyramid":`),
		change(row, `"type":`, `"extra":true,"type":`),
		change(row, "00:00:01Z", "00:00:01.0000000000Z"),
		change(row, "evt18", strings.Repeat("x", 129)),
		append(append([]byte(nil), row...), 0xff),
	} {
		if _, ok := decode(bad, "wt_alpha", "pyramid.core"); ok {
			t.Fatalf("bad evidence %d accepted", i)
		}
	}
}

func TestBoundsAndCursorConflicts(t *testing.T) {
	ctx := t.Context()
	r := register(t, open(t, temp(t)), plain(t))
	row := observation(t, r)
	commit(t, r, Batch{Source: "pyramid.core", Next: "a", Observations: []json.RawMessage{row}}, Result{Added: 1})
	start := snapshot(t, r)
	for _, bad := range []Batch{
		{Source: "pyramid.core", After: "a", Next: "a"},
		{Source: "/raw/path", Next: "b"},
		{Source: "pyramid.core", After: "a", Next: "b", Observations: make([]json.RawMessage, MaxRows+1)},
		{Source: "pyramid.core", After: "a", Next: "b", Observations: []json.RawMessage{make([]byte, MaxBytes+1)}},
	} {
		if _, err := r.Commit(ctx, bad); !errors.Is(err, ErrBatch) {
			t.Fatalf("limits %v", err)
		}
	}
	for _, next := range []string{"a", "b"} {
		if _, err := r.Commit(ctx, Batch{Source: "pyramid.core", Next: next}); !errors.Is(err, ErrCursor) {
			t.Fatalf("stale cursor %v", err)
		}
	}
	if _, err := r.History(ctx, 0, MaxRows+1); !errors.Is(err, ErrBatch) {
		t.Fatal("unbounded history page")
	}
	if snapshot(t, r) != start {
		t.Fatal("rejected writes changed state")
	}
	wantPosition(t, r, "pyramid.core", "a")
}

func TestConcurrentPublicationAndRevocation(t *testing.T) {
	ctx := t.Context()
	s := open(t, temp(t))
	r := register(t, s, plain(t))
	initial := snapshot(t, r)
	sub, err := r.Subscribe(ctx, initial.Cursor)
	must(t, err)
	const writers = 16
	var wg sync.WaitGroup
	row := observation(t, r)
	for i := range writers {
		wg.Go(func() {
			key := fmt.Sprintf("source%d", i)
			result, err := r.Commit(ctx, Batch{Source: key, Next: "p1", Observations: []json.RawMessage{change(row, "pyramid.core", key)}})
			if err != nil || result.Added != 1 {
				t.Errorf("source %d result %+v, error %v", i, result, err)
			}
		})
	}
	wg.Wait()
	if got := snapshot(t, r); got.Events != writers || len(sub.Changed) != 1 {
		t.Fatal("writers lost updates or hints failed to coalesce")
	}
	if _, err := r.Subscribe(ctx, initial.Cursor); !errors.Is(err, ErrCursor) {
		t.Fatal("snapshot/subscribe gap missed")
	}
	var cancel context.CancelFunc
	collector, cancel := context.WithCancel(ctx)
	defer cancel()
	wg.Go(func() {
		select {
		case <-r.Done():
			cancel()
		case <-ctx.Done():
		}
	})
	for range writers {
		wg.Go(func() {
			_, err := r.Snapshot(ctx)
			if err != nil && !errors.Is(err, ErrScope) {
				t.Errorf("read racing revocation: %v", err)
			}
		})
	}
	must(t, s.Revoke(ctx, r.ID()))
	wg.Wait()
	if collector.Err() == nil {
		t.Fatal("collector did not stop")
	}
	assertClosed(t, sub.Changed)
	sub.Close()
	if _, err := r.Commit(ctx, Batch{Source: "ci", Next: "x"}); !errors.Is(err, ErrScope) {
		t.Fatalf("write after revoke %v", err)
	}
}

func assertClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("retired channel leaked a queued hint")
		}
	default:
		t.Fatal("retired channel remains open")
	}
}
