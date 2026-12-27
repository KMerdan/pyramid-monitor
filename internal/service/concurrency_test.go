package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/store"
	"golang.org/x/sys/unix"
)

func descriptors(t *testing.T) int {
	t.Helper()
	path := "/dev/fd"
	if runtime.GOOS == "linux" {
		path = "/proc/self/fd"
	}
	// On macOS /dev/fd can include holes. ReadDir may try to lstat
	// them when the entry type is unknown and fail the entire sample.
	dir, err := os.Open(path)
	check(t, err)
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	check(t, err)
	count := 0
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		check(t, err)
		if uintptr(fd) == dir.Fd() {
			continue // the sampler itself
		}
		_, err = unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if errors.Is(err, unix.EBADF) {
			continue // closed before or during enumeration
		}
		check(t, err)
		count++
	}
	return count
}

func assertChange(t *testing.T, c net.Conn, id, sub, cursor string) {
	t.Helper()
	msg := read(t, c)
	p := decode(msg["params"])
	if msg.str("method") != "monitor.changed" || p.str("worktree_id") != id ||
		p.str("subscription_id") != sub || p.str("cursor") != cursor {
		t.Fatalf("wrong hint %s", msg)
	}
}

func TestSixReadersAndCleanup(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a)
	before, threads := descriptors(t), runtime.NumGoroutine()
	var clients [6]*net.UnixConn
	var handles [6]string
	view, err := f.a.Snapshot(t.Context())
	check(t, err)
	connect := func(i int) {
		clients[i] = f.hello(t)
		handles[i] = subscribe(t, clients[i], f.a, view.Cursor)
	}
	connect(0)
	// Force backpressure on one writer, then stop reading from it.
	check(t, clients[0].SetReadBuffer(512))
	f.srv.mu.Lock()
	for peer := range f.srv.grants[f.a.ID()].clients {
		err = peer.SetWriteBuffer(512)
	}
	f.srv.mu.Unlock()
	check(t, err)
	for i := 1; i < len(clients); i++ {
		connect(i)
	}
	if f.src.active.Load() != 6 {
		t.Fatal("expected six readers")
	}
	peak := descriptors(t)
	if peak < before+len(clients) {
		t.Fatalf("descriptor sample missed active readers: before %d, peak %d", before, peak)
	}
	started := time.Now()
	for n := 1; n <= 32; n++ {
		check(t, commit(t.Context(), f.a, n))
		view, err = f.a.Snapshot(t.Context())
		check(t, err)
		for i := 1; i < len(clients); i++ {
			assertChange(t, clients[i], f.a.ID(), handles[i], view.Cursor)
		}
		check(t, clients[1].Close())
		connect(1)
	}
	reply := rpc(t, clients[2], "unsubscribe", map[string]any{"worktree_id": f.a.ID(), "subscription_id": handles[2]})
	if decode(reply["result"]).str("kind") != "unsubscribed" {
		t.Fatal("unsubscribe failed")
	}
	for _, c := range clients {
		c.Close()
	}
	eventually(t, func() bool {
		return f.src.active.Load() == 0 && descriptors(t) <= before && runtime.NumGoroutine() <= threads
	})
	t.Logf("32 publications, 5 healthy readers, 1 stalled, 32 reconnects in %s; descriptors %d → %d → %d; goroutines %d → %d",
		time.Since(started), before, peak, descriptors(t), threads, runtime.NumGoroutine())
	check(t, Consume(t.Context(), f.home, f.a.ID(), false, &bytes.Buffer{}))
	// A client with an incomplete frame cannot hold shutdown open.
	idle := f.dial(t)
	_, err = idle.Write([]byte{0, 0})
	check(t, err)
	f.stop()
	expectClosed(t, idle)
	if _, err := os.Lstat(filepath.Join(f.dir, socketName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("socket not cleaned up")
	}
}

func TestSubscribePublicationRace(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a)
	var replay, resync int
	for n := 1; n <= 16; n++ {
		c := f.hello(t)
		before, err := f.a.Snapshot(t.Context())
		check(t, err)
		done := make(chan error, 1)
		go func() { done <- commit(t.Context(), f.a, n) }()
		reply := rpc(t, c, "subscribe", map[string]any{"worktree_id": f.a.ID(), "after": before.Cursor})
		check(t, <-done)
		after, err := f.a.Snapshot(t.Context())
		check(t, err)
		if _, failed := reply["error"]; failed {
			wantFault(t, reply, expired)
			latest := rpc(t, c, "snapshot", map[string]any{"worktree_id": f.a.ID()})
			if decode(latest["result"]).str("cursor") != after.Cursor {
				t.Fatal("incoherent resnapshot")
			}
			resync++
		} else {
			sub := decode(reply["result"]).str("subscription_id")
			assertChange(t, c, f.a.ID(), sub, after.Cursor)
			replay++
		}
		c.Close()
	}
	t.Logf("16 races, %d acknowledged then changed, %d required resnapshot", replay, resync)
}

type lines chan reading

func (dst lines) Write(b []byte) (int, error) {
	var r reading
	if err := json.Unmarshal(b, &r); err != nil {
		return 0, err
	}
	select {
	case dst <- r:
		return len(b), nil
	default:
		return 0, errors.New("excessive watch output")
	}
}

func (dst lines) expect(t *testing.T, id string, n uint64) {
	t.Helper()
	select {
	case r := <-dst:
		m := r.Metrics["implemented"]
		if r.ID != id || m.Value == nil || *m.Value != n {
			t.Fatalf("expected %d events; got %+v", n, r)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("watch output timed out")
	}
}

func TestWatchAcrossRestarts(t *testing.T) {
	f := newFixture(t)
	f.start(t, f.a)
	root, id := f.a.Root(), f.a.ID()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := make(lines, 4)
	done := make(chan error, 1)
	go func() { done <- Consume(ctx, f.home, id, true, out) }()
	out.expect(t, id, 0)
	restart := func(publish bool) {
		f.stop()
		check(t, f.registry.Close())
		var err error
		f.registry, err = store.Open(t.Context(), f.dir)
		check(t, err)
		f.a, err = f.registry.Resume(t.Context(), id, root)
		check(t, err)
		if publish {
			check(t, commit(t.Context(), f.a, 2))
		}
		f.start(t, f.a)
		eventually(t, func() bool { return f.src.active.Load() == 1 })
	}
	restart(false)
	check(t, commit(t.Context(), f.a, 1))
	out.expect(t, id, 1)
	restart(true)
	out.expect(t, id, 2)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watch was not cancelled")
	}
	eventually(t, func() bool { return f.src.active.Load() == 0 })
	t.Log("watch emitted 0 → 1 → 2 across a same-cursor restart and a restart with a missed commit")
}
