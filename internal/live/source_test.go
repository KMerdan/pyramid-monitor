package live

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	"github.com/KMerdan/pyramid-monitor/internal/refresh"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// Generate the hook's on-disk representation without installing any hooks.
func request(t *testing.T, dir, key string, in, out int) {
	t.Helper()
	row := map[string]any{"inputTokens": in, "outputTokens": out, "totalTokens": in + out, "cachedInputTokens": 0, "reasoningOutputTokens": 0, "origin": digest("synthetic")}
	body, err := json.Marshal(row)
	must(t, err)
	name := digest("turn") + "-" + digest(key) + "-" + digest(string(body)) + ".json"
	row["at"] = "2020-01-01T00:00:00.000Z"
	row["schema"] = "orca-codex-request-v1"
	body, err = json.Marshal(row)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, name), body, 0600))
}

func TestSharedCollectorPublicationAndRevocation(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	t.Setenv("HOME", home)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	account := filepath.Join(home, "Library/Application Support/orca/codex-accounts/fixture/home")
	state := filepath.Join(home, "state")
	must(t, os.MkdirAll(account, 0700))
	must(t, os.Mkdir(state, 0700))
	db, err := store.Open(ctx, state)
	must(t, err)
	defer db.Close()
	register := func(name string) *store.Registration {
		root := filepath.Join(home, name)
		must(t, os.MkdirAll(filepath.Join(root, "meta"), 0700))
		r, err := db.Register(ctx, store.Project{Root: root, Metadata: "meta", Plain: true})
		must(t, err)
		return r
	}
	a, b := register("a"), register("b")
	dir, err := (codex.Scope{WorktreeID: a.ID(), Checkout: a.Root(), AccountHome: account}).Location()
	must(t, err)
	must(t, os.MkdirAll(dir, 0700))
	request(t, dir, "first", 80, 20)
	regs := []*store.Registration{a, b}
	cfg := refresh.Config{PollOnly: true, Interval: time.Hour}
	for _, bad := range []Options{{}, {Runtime: home}, {Account: account, Receipts: true}, {Account: home}} {
		if _, stop, err := start(ctx, regs, bad, cfg); err == nil {
			stop()
			t.Fatal("accepted incomplete collector configuration")
		}
	}
	src, stop, err := start(ctx, regs, Options{Account: account}, cfg)
	must(t, err)
	defer stop()
	read := func(r *store.Registration) service.Snapshot { s, err := src.Snapshot(ctx, r); must(t, err); return s }
	check := func(s service.Snapshot, want uint64, fresh string) {
		t.Helper()
		m := s.Metrics["measured_tokens"]
		if m.Value == nil || *m.Value != want || s.Freshness != fresh || s.AsOf.IsZero() {
			t.Fatalf("expected %s %d, got %s %+v", fresh, want, s.Freshness, m)
		}
	}
	initial := read(a)
	check(initial, 100, "current")
	if other := read(b); other.Metrics["measured_tokens"].State != "unavailable" || other.Cursor == initial.Cursor {
		t.Fatal("leaked another project's reading")
	}
	changes, closeSub, err := src.Subscribe(ctx, a, initial.Cursor)
	must(t, err)
	defer closeSub()
	update := func() service.Snapshot {
		t.Helper()
		src.(*source).bindings[a].Hint()
		select {
		case _, ok := <-changes:
			if !ok {
				t.Fatal("unexpected disconnect")
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return read(a)
	}
	request(t, dir, "retry", 30, 10)
	second := update()
	check(second, 140, "current")
	reporter := src.(service.Reporter)
	window := service.Window{Start: "2019-12-30", End: "2020-01-06", TimeZone: "UTC"}
	report, err := reporter.Report(ctx, a, second.AsOf, window)
	must(t, err)
	if report.Cursor != second.Cursor || report.Metrics["usage.measured_tokens"].Value == nil || *report.Metrics["usage.measured_tokens"].Value != 140 ||
		report.Metrics["events"].Value == nil || *report.Metrics["events"].Value != 2 || report.Metrics["current.implemented"].Value != nil {
		t.Fatal("weekly report omitted or duplicated private counter data")
	}
	empty, err := reporter.Report(ctx, b, second.AsOf, window)
	must(t, err)
	if empty.Metrics["usage.measured_tokens"].Value != nil || *empty.Metrics["window.empty"].Value != 1 {
		t.Fatal("another project appeared in weekly report")
	}
	if _, _, err := src.Subscribe(ctx, a, initial.Cursor); !errors.Is(err, store.ErrCursor) {
		t.Fatal("accepted expired cursor")
	}
	must(t, os.Chmod(dir, 0755))
	stale := update()
	check(stale, 140, "stale")
	report, err = reporter.Report(ctx, a, stale.AsOf, window)
	must(t, err)
	if report.Freshness != "stale" || report.Cursor != stale.Cursor || *report.Metrics["window.incomplete"].Value != 1 {
		t.Fatal("stale report marked current")
	}
	if stale.AsOf != second.AsOf || stale.Cursor == second.Cursor {
		t.Fatal("stale data relabeled")
	}
	must(t, os.Chmod(dir, 0700))
	check(update(), 140, "current")
	snap, err := a.Snapshot(ctx)
	must(t, err)
	if snap.Events != 2 {
		t.Fatalf("duplicate ingestion: %d", snap.Events)
	}
	must(t, db.Revoke(ctx, a.ID()))
	select {
	case _, ok := <-changes:
		if ok {
			t.Fatal("notification after revocation")
		}
	case <-ctx.Done():
		t.Fatal("subscription not retired")
	}
	if _, err := src.Snapshot(ctx, a); !errors.Is(err, store.ErrScope) {
		t.Fatal("revoked registration still readable")
	}
	if _, err := reporter.Report(ctx, a, second.AsOf, window); !errors.Is(err, store.ErrScope) {
		t.Fatal("served report after revocation")
	}
	if read(b).Metrics["measured_tokens"].Value != nil {
		t.Fatal("unrelated grant changed")
	}
}
