//go:build qualification

package live

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/refresh"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"golang.org/x/sys/unix"
)

// Count the real subscription capacity without draining or wrapping hints.
type measuredSource struct {
	service.Source
	capacity atomic.Int32
}

func (m *measuredSource) Subscribe(ctx context.Context, r *store.Registration, cursor string) (<-chan struct{}, func(), error) {
	ch, stop, err := m.Source.Subscribe(ctx, r, cursor)
	if err == nil {
		m.capacity.Store(int32(cap(ch)))
	}
	return ch, stop, err
}

func openFDs(t *testing.T) int {
	dir := "/dev/fd"
	if runtime.GOOS == "linux" {
		dir = "/proc/self/fd"
	}
	f, err := os.Open(dir)
	must(t, err)
	names, err := f.Readdirnames(-1)
	must(t, err)
	must(t, f.Close())
	n := 0
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		must(t, err)
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil {
			n++
		}
	}
	return n
}

// Run as a disposable process via qualification/run.py. Only stdin carries
// test controls. Socket clients use the production v1 methods unchanged.
func TestQualificationObserver(t *testing.T) {
	home := os.Getenv("QUALIFICATION_HOME")
	if home == "" {
		t.Skip("run from the qualification driver")
	}
	if home != os.Getenv("HOME") || !filepath.IsAbs(home) || !strings.HasPrefix(filepath.Base(home), "pm14-") {
		t.Fatal("expected a disposable home")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir, err := service.Prepare(home)
	must(t, err)
	db, err := store.Open(ctx, dir)
	must(t, err)
	defer db.Close()
	var ids []string
	read := func(name string, out any) {
		body, err := os.ReadFile(filepath.Join(home, name))
		must(t, err)
		must(t, json.Unmarshal(body, out))
	}
	send := func(data any) { must(t, json.NewEncoder(os.Stdout).Encode(data)) }
	mode := os.Getenv("QUALIFICATION_MODE")
	if mode == "enroll" {
		for i := range 6 {
			reg, err := db.Register(ctx, store.Project{Root: filepath.Join(home, fmt.Sprintf("w%d", i)), Metadata: ".pyramid"})
			must(t, err)
			ids = append(ids, reg.ID())
		}
		raw, err := json.Marshal(ids)
		must(t, err)
		must(t, os.WriteFile(filepath.Join(home, "grants.json"), raw, 0600))
		return
	}
	read("grants.json", &ids)
	var opts Options
	read("observer.json", &opts)
	var regs []*store.Registration
	for i, id := range ids {
		r, err := db.Resume(ctx, id, filepath.Join(home, fmt.Sprintf("w%d", i)))
		must(t, err)
		regs = append(regs, r)
	}
	src, stop, err := start(ctx, regs, opts, refresh.Config{PollOnly: mode == "loss"})
	must(t, err)
	defer stop()
	m := &measuredSource{Source: src}
	server := service.New(home, db, m)
	for _, r := range regs {
		must(t, server.Register(ctx, r))
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	pool := src.(*source).bindings
	send(map[string]bool{"ready": true})
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		switch scanner.Text() {
		case "stats":
			var self, children unix.Rusage
			must(t, unix.Getrusage(unix.RUSAGE_SELF, &self))
			must(t, unix.Getrusage(unix.RUSAGE_CHILDREN, &children))
			var mem runtime.MemStats
			runtime.ReadMemStats(&mem)
			send(map[string]any{
				"cpu_us":       (self.Utime.Nano() + self.Stime.Nano()) / 1000,
				"child_cpu_us": (children.Utime.Nano() + children.Stime.Nano()) / 1000,
				"heap_bytes":   mem.HeapAlloc, "goroutines": runtime.NumGoroutine(), "fds": openFDs(t),
				"queue": pool[regs[0]].QualificationStats(), "requests": service.QualificationQueue,
				"hints": m.capacity.Load(),
			})
		case "pressure":
			n, err := server.QualificationPressure(regs[0].ID())
			must(t, err)
			send(map[string]int{"writers": n})
		case "replay":
			r := regs[0]
			snap, err := pool[r].Snapshot(ctx)
			must(t, err)
			rows := snap.Value.native.Observations
			body, err := json.Marshal(rows[len(rows)-1])
			must(t, err)
			before, err := r.Snapshot(ctx)
			must(t, err)
			pos, err := r.Position(ctx, "pyramid.core")
			must(t, err)
			got, err := r.Commit(ctx, store.Batch{Source: "pyramid.core", After: pos, Next: "fixture-replay", Observations: []json.RawMessage{body}})
			must(t, err)
			after, err := r.Snapshot(ctx)
			must(t, err)
			send(map[string]any{"before": before.Events, "after": after.Events, "result": got})
		case "proof":
			var result []map[string]any
			for _, r := range regs {
				v, err := pool[r].Snapshot(ctx)
				must(t, err)
				rows, err := r.History(ctx, 0, store.MaxRows)
				must(t, err)
				var events []string
				valid := !v.Stale && v.Value.native.WorktreeID == r.ID()
				for _, row := range rows {
					var item pyramid.Observation
					must(t, json.Unmarshal(row.Body, &item))
					valid = valid && item.WorktreeID == r.ID()
					events = append(events, item.ID)
				}
				slices.Sort(events)
				result = append(result, map[string]any{
					"graph": v.Value.native.Context.GraphVersion, "events": len(events), "scoped": valid,
					"digest": fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(events, "\n")))),
					"cursor": v.Cursor,
				})
			}
			send(map[string]any{"states": result})
		default:
			t.Fatal("unknown test control")
		}
	}
	cancel()
	must(t, <-done)
}
