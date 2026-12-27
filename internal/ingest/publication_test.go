package ingest

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func TestPublicationConflictCannotAdvanceTheLiveCursor(t *testing.T) {
	ctx := t.Context()
	temp := func() string {
		d, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil || os.Chmod(d, 0700) != nil {
			t.Fatal("fixture")
		}
		return d
	}
	db, err := store.Open(ctx, temp())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := temp()
	if err := os.Mkdir(filepath.Join(d, "metadata"), 0700); err != nil {
		t.Fatal(err)
	}
	reg, err := db.Register(ctx, store.Project{Root: d, Metadata: "metadata", Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 4, 12, 8, 0, 0, 0, time.UTC)
	items := []pyramid.Observation{{
		Schema: "monitor-observation-v1", Source: "pyramid.core", WorktreeID: reg.ID(), ID: "ev1", Type: "pyramid.audit.pass",
		Time: at, ObservedAt: at, Freshness: "current", Provenance: pyramid.Provenance{Basis: "published", Adapter: "pyramid"},
		Data:    pyramid.Evidence{Phase: "audit", Outcome: "passed"},
		Pyramid: pyramid.Context{PlanID: "plan", PlanRevision: 1, GraphVersion: 1, ContextID: "CTX-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	}}
	if err := Publication(ctx, reg, items, nil); err != nil {
		t.Fatal(err)
	}
	first, err := reg.Snapshot(ctx)
	if err != nil || first.Events != 1 {
		t.Fatal(first, err)
	}
	items[0].ObservedAt = at.Add(time.Second)
	if err := Publication(ctx, reg, items, nil); err != nil {
		t.Fatal(err)
	}
	items[0].Data.Outcome = "failed"
	for range 2 {
		if !errors.Is(Publication(ctx, reg, items, nil), store.ErrBatch) {
			t.Fatal("accepted conflict")
		}
	}
	if last, err := reg.Snapshot(ctx); err != nil || last != first {
		t.Fatal("publication drift", last, err)
	}
}
