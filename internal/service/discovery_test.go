package service

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func TestDiscoveryBoundaries(t *testing.T) {
	home := shortHome(t)
	outside := shortHome(t)
	dir := filepath.Join(home, directory)
	check(t, os.Symlink(outside, dir))
	if _, err := Prepare(home); !errors.Is(err, store.ErrState) {
		t.Fatal("followed service directory link")
	}
	check(t, os.Remove(dir))
	check(t, os.Mkdir(dir, 0700))
	check(t, os.Chmod(dir, 0755))
	if _, err := Prepare(home); !errors.Is(err, store.ErrState) {
		t.Fatal("accepted shared directory")
	}
	check(t, os.Chmod(dir, 0700))
	path := filepath.Join(dir, socketName)
	check(t, os.WriteFile(path, []byte("sentinel"), 0600))
	if _, _, err := listen(dir); !errors.Is(err, store.ErrState) {
		t.Fatal("replaced unrelated file")
	}
	content, err := os.ReadFile(path)
	check(t, err)
	if string(content) != "sentinel" {
		t.Fatal("overwrote unrelated file")
	}
	check(t, os.Remove(path))
	ln, cleanup, err := listen(dir)
	check(t, err)
	defer cleanup()
	if _, _, err := listen(dir); !errors.Is(err, store.ErrState) {
		t.Fatal("displaced live socket")
	}
	check(t, ln.Close())
	_, cleanupDead, err := listen(dir)
	check(t, err)
	cleanupDead()
	long := filepath.Join(home, strings.Repeat("a", 104))
	check(t, os.Mkdir(long, 0700))
	if _, err := Prepare(long); !errors.Is(err, store.ErrState) {
		t.Fatal("overlong address accepted")
	}
}

func TestPeerAndMalformedFrame(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a)
	conn := f.dial(t)
	fd, err := conn.SyscallConn()
	check(t, err)
	uid := uint32(os.Geteuid())
	var correct, other bool
	check(t, fd.Control(func(fd uintptr) { correct = peerIs(int(fd), uid); other = peerIs(int(fd), uid+1) }))
	if !correct || other {
		t.Fatal("incorrect peer credentials")
	}
	// A complete malformed frame gets a parse error. An invalid length closes.
	_, err = conn.Write([]byte{0, 0, 0, 2, '[', ']'})
	check(t, err)
	reply := read(t, conn)
	wantFault(t, reply, parseError)
	if string(reply["id"]) != "null" {
		t.Fatal("parse error had a request ID")
	}
	_, err = conn.Write([]byte{0, 0, 0, 0})
	check(t, err)
	expectClosed(t, conn)
}

func TestSocketReplacementBeforeCleanup(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a)
	socket := filepath.Join(f.dir, socketName)
	check(t, os.Remove(socket))
	check(t, os.WriteFile(socket, []byte("replacement"), 0600))
	f.stop()
	content, err := os.ReadFile(socket)
	check(t, err)
	if !bytes.Equal(content, []byte("replacement")) {
		t.Fatal("cleanup touched replacement")
	}
}

func TestResetAndRepeatedHints(t *testing.T) {
	f := newFixture(t)
	f.src.hints = make(chan chan struct{}, 2)
	f.start(t, f.a)
	c := f.hello(t)
	view, err := f.a.Snapshot(t.Context())
	check(t, err)
	sub := subscribe(t, c, f.a, view.Cursor)
	hints := <-f.src.hints
	for range 2 {
		hints <- struct{}{}
		assertChange(t, c, f.a.ID(), sub, view.Cursor)
	}
	close(hints)
	msg := read(t, c)
	p := decode(msg["params"])
	if msg.str("method") != "monitor.resync" || p.str("reason") != "reset" || p.str("subscription_id") != sub ||
		f.src.active.Load() != 0 {
		t.Fatalf("watch not reset %s", msg)
	}
	if subscribe(t, c, f.a, view.Cursor) == sub {
		t.Fatal("subscription ID reused")
	}
}

func TestNoUnapprovedDataOrHostDetails(t *testing.T) {
	for _, state := range []string{"current", "unknown", "stale"} {
		count := uint64(1 << 53)
		view := Snapshot{AsOf: time.Now(), Freshness: state, Cursor: "v1", Metrics: map[string]Metric{"events": {State: "known", Value: &count}}}
		if view.valid() {
			t.Fatal("unsafe numeric precision")
		}
		count--
		if !view.valid() {
			t.Fatal("safe quantity rejected")
		}
		for _, metric := range []Metric{{State: "known"}, {State: "unknown"}, {State: "partial", Value: &count}, {State: "unavailable", Reason: "raw-error"}, {State: "unavailable", Reason: "unsupported", Value: &count}} {
			view.Metrics["events"] = metric
			if view.valid() {
				t.Fatalf("invalid metric %+v", metric)
			}
		}
	}
	c := client{conn: nil, scope: "a", sub: "s"}
	for _, raw := range []string{
		`{"jsonrpc":"2.0","method":"monitor.changed","params":{"worktree_id":"b","subscription_id":"s","cursor":"v1"}}`,
		`{"jsonrpc":"2.0","method":"monitor.changed","params":{"worktree_id":"a","subscription_id":"old","cursor":"v1"}}`,
		`{"jsonrpc":"2.0","method":"monitor.resync","params":{"worktree_id":"a","subscription_id":"s","reason":"private"}}`,
	} {
		if c.notification(decode([]byte(raw))) {
			t.Fatal("accepted malformed notification")
		}
	}
}
