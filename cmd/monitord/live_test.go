package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func testHome(t *testing.T) (string, string) {
	t.Helper()
	tmp, err := os.MkdirTemp("/tmp", "daemon-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	home, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	root := filepath.Join(home, "example")
	if err := os.MkdirAll(filepath.Join(root, ".pyramid"), 0700); err != nil {
		t.Fatal(err)
	}
	return home, root
}

func TestExplicitRegistrationOnly(t *testing.T) {
	home, root := testHome(t)
	var id bytes.Buffer
	if err := run([]string{"register", "-root", root, "-plain", "-metadata", ".pyramid"}, &id); err != nil {
		t.Fatal(err)
	}
	scope := strings.TrimSpace(id.String())
	if len(scope) != 32 {
		t.Fatal("expected opaque grant ID")
	}
	args := []string{"serve", "-grant", scope + "=" + root}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- live(ctx, args, io.Discard) }()
	end := time.Now().Add(4 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(home, ".pyramid-monitor", "orca-v1.json")); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("service not ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
	var out bytes.Buffer
	if err := service.Consume(t.Context(), home, scope, false, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"events":{"state":"known","value":0}`) || !strings.Contains(out.String(), `"freshness":"unknown"`) {
		t.Fatalf("unexpected snapshot %s", out.String())
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"revoke", "-worktree", scope}, io.Discard); err != nil {
		t.Fatal(err)
	}
	limited, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := live(limited, args, io.Discard); err != store.ErrScope {
		t.Fatalf("revoked grant auto-enrolled: %v", err)
	}
}

func TestEventReport(t *testing.T) {
	home, root := testHome(t)
	ctx := t.Context()
	dir, err := service.Prepare(home)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	reg, err := registry.Register(ctx, store.Project{Root: root, Plain: true, Metadata: ".pyramid"})
	if err != nil {
		t.Fatal(err)
	}
	// New York's spring change makes March 8 a 23-hour day. Include local
	// midnight and a fixed cutoff. Omit the second after it and the next day.
	times := []string{"2026-03-08T04:59:59Z", "2026-03-08T05:00:00Z", "2026-03-08T20:00:00Z", "2026-03-08T20:00:01Z", "2026-03-09T04:00:00Z"}
	batch := store.Batch{Source: "ci", Next: "done"}
	for i, at := range times {
		body := fmt.Sprintf(`{"schema":"monitor-observation-v1","worktree_id":"%s","id":"run%d","source":"ci","type":"ci.test.finished","time":"%s","observed_at":"2026-03-09T05:00:00Z","freshness":"current","provenance":{"adapter":"junit","basis":"published"},"data":{"subject":"test7","outcome":"passed"}}`, reg.ID(), i, at)
		batch.Observations = append(batch.Observations, json.RawMessage(body))
	}
	result, err := reg.Commit(ctx, batch)
	if err != nil || result.Added != 5 {
		t.Fatalf("commit: %+v %v", result, err)
	}
	src := historySource{}
	window := service.Window{Start: "2026-03-08", End: "2026-03-09", TimeZone: "America/New_York"}
	for _, tc := range []struct {
		at   string
		want uint64
	}{{"2026-03-08T20:00:00Z", 2}, {"2026-03-09T04:00:00Z", 3}} {
		at, _ := time.Parse(time.RFC3339, tc.at)
		view, err := src.Report(ctx, reg, at, window)
		if err != nil || !view.AsOf.Equal(at) || *view.Metrics["events"].Value != tc.want {
			t.Fatalf("report %v %v", view, err)
		}
	}
}
