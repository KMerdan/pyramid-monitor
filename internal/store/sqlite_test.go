package store

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"modernc.org/sqlite"
)

func resume(t *testing.T, s *Store, id, root string) *Registration {
	t.Helper()
	r, err := s.Resume(t.Context(), id, root)
	must(t, err)
	return r
}

func seed(t *testing.T, r *Registration) {
	t.Helper()
	commit(t, r, Batch{Source: "pyramid.core", Next: "p1", Observations: []json.RawMessage{observation(t, r)}}, Result{Added: 1})
}

func secondBatch(t *testing.T, r *Registration) Batch {
	t.Helper()
	row := observation(t, r)
	batch := Batch{Source: "pyramid.core", After: "p1", Next: "p2"}
	for i := range 16 {
		batch.Observations = append(batch.Observations, change(row, "evt18", fmt.Sprintf("retry-%d", i)))
	}
	return batch
}

func TestWALCrashRecovery(t *testing.T) {
	// In the child only, interrupt the actual Commit after the event inserts
	// and aggregate update, at the final source-position write. No defer or
	// Close runs. A small cache forces dirty pages to spill to the WAL.
	if os.Getenv("M04_CRASH_CHILD") == "yes" {
		must(t, sqlite.RegisterScalarFunction("test_interrupt", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
			os.Exit(37)
			return nil, nil
		}))
		s := open(t, os.Getenv("M04_STATE"))
		r := resume(t, s, os.Getenv("M04_ID"), os.Getenv("M04_ROOT"))
		_, err := r.db.Exec(`PRAGMA cache_size=2;
			CREATE TEMP TRIGGER crash BEFORE INSERT ON positions BEGIN SELECT test_interrupt(); END;`)
		must(t, err)
		_, err = r.Commit(t.Context(), secondBatch(t, r))
		t.Fatalf("write interruption failed: %v", err)
	}
	state := temp(t)
	s := open(t, state)
	r := register(t, s, plain(t))
	seed(t, r)
	before := snapshot(t, r)
	for _, db := range []*sql.DB{s.catalog, r.db} {
		var mode string
		must(t, db.QueryRow("PRAGMA journal_mode").Scan(&mode))
		if mode != "wal" || db.Stats().MaxOpenConnections != 1 {
			t.Fatal("expected WAL and a single writer")
		}
	}
	must(t, s.Close())
	assertClosed(t, r.Done())
	binary, err := os.Executable()
	must(t, err)
	child := exec.CommandContext(t.Context(), binary, "-test.run=^TestWALCrashRecovery$")
	child.Env = []string{"M04_CRASH_CHILD=yes", "M04_STATE=" + state, "M04_ID=" + r.ID(), "M04_ROOT=" + r.Root()}
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 37 {
		t.Fatalf("child exit %v: %s", err, out)
	}
	wal, err := os.Stat(s.path(r.ID()) + "-wal")
	must(t, err)
	if wal.Size() == 0 {
		t.Fatal("no interrupted WAL pages")
	}
	s = open(t, state)
	r = resume(t, s, r.ID(), r.Root())
	wantPosition(t, r, "pyramid.core", "p1")
	history, err := r.History(t.Context(), 0, MaxRows)
	must(t, err)
	if snapshot(t, r) != before || len(history) != 1 {
		t.Fatal("uncommitted pages survived crash")
	}
	batch := secondBatch(t, r)
	commit(t, r, batch, Result{Added: 16})
	after := snapshot(t, r)
	must(t, s.Close())
	s = open(t, state)
	r = resume(t, s, r.ID(), r.Root())
	commit(t, r, batch, Result{Replayed: true})
	wantPosition(t, r, "pyramid.core", "p2")
	history, err = r.History(t.Context(), 0, MaxRows)
	must(t, err)
	if snapshot(t, r) != after || after.Events != 17 || len(history) != 17 || before.Cursor == after.Cursor {
		t.Fatal("replay changed the recovered publication")
	}
	t.Log("WAL trace: 1/p1 → exit 37 at position update → 1/p1 → retry 17/p2 → restart and replay 17/p2")
}

func TestLockedDatabaseAndScopedDeletion(t *testing.T) {
	ctx := t.Context()
	state := temp(t)
	s := open(t, state)
	a, b := register(t, s, plain(t)), register(t, s, plain(t))
	seed(t, a)
	before := snapshot(t, a)
	sub, err := a.Subscribe(ctx, before.Cursor)
	must(t, err)
	lock, err := sql.Open("sqlite", s.path(a.ID()))
	must(t, err)
	defer lock.Close()
	lock.SetMaxOpenConns(1)
	_, err = lock.Exec("BEGIN IMMEDIATE")
	must(t, err)

	failed := make(chan error, 1)
	batch := secondBatch(t, a)
	start := time.Now()
	go func() { _, err := a.Commit(ctx, batch); failed <- err }()
	seed(t, b)
	var busy *sqlite.Error
	if err := <-failed; !errors.As(err, &busy) || busy.Code() != 5 || time.Since(start) > 3*time.Second {
		t.Fatalf("expected bounded SQLITE_BUSY, got %v", err)
	}
	if snapshot(t, a) != before || len(sub.Changed) != 0 {
		t.Fatal("failed transaction published")
	}
	wantPosition(t, a, "pyramid.core", "p1")
	if snapshot(t, b).Events != 1 {
		t.Fatal("healthy registration blocked")
	}
	must(t, s.Revoke(ctx, a.ID()))
	assertClosed(t, sub.Changed)
	assertClosed(t, a.Done())
	_, err = lock.Exec("ROLLBACK")
	must(t, err)
	must(t, lock.Close())
	must(t, s.Close())
	s = open(t, state)
	if _, err := s.Resume(ctx, a.ID(), a.Root()); !errors.Is(err, ErrScope) {
		t.Fatal("revocation did not survive restart")
	}
	must(t, s.Delete(ctx, a.ID()))
	files, err := filepath.Glob(s.path(a.ID()) + "*")
	must(t, err)
	if len(files) != 0 {
		t.Fatal("deleted scope retained database files")
	}
	b = resume(t, s, b.ID(), b.Root())
	wantPosition(t, b, "pyramid.core", "p1")
	commit(t, b, secondBatch(t, b), Result{Added: 16})
	if got := snapshot(t, b); got.Events != 17 {
		t.Fatalf("healthy scope after deletion %+v", got)
	}
	fresh := register(t, s, a.project)
	if fresh.ID() == a.ID() || snapshot(t, fresh).Events != 0 {
		t.Fatal("re-enrollment inherited data")
	}
	wantPosition(t, fresh, "pyramid.core", "")
}

func TestMigrateV1AndRejectFuture(t *testing.T) {
	ctx := t.Context()
	state := temp(t)
	s := open(t, state)
	r := register(t, s, plain(t))
	seed(t, r)
	before := snapshot(t, r)
	// Construct a v1 database with real v1 evidence and a receipt.
	_, err := r.db.Exec(`ALTER TABLE state DROP COLUMN invalid;
		ALTER TABLE state DROP COLUMN conflicts;
		PRAGMA user_version=1;`)
	must(t, err)
	must(t, s.Close())
	s = open(t, state)
	r = resume(t, s, r.ID(), r.Root())
	var version int
	must(t, r.db.QueryRow("PRAGMA user_version").Scan(&version))
	if version != 2 || snapshot(t, r) != before {
		t.Fatal("migration reset state")
	}
	wantPosition(t, r, "pyramid.core", "p1")
	history, err := r.History(ctx, 0, 10)
	must(t, err)
	if len(history) != 1 {
		t.Fatal("migration lost history")
	}
	commit(t, r, Batch{Source: "pyramid.core", Next: "p1", Observations: []json.RawMessage{observation(t, r)}}, Result{Replayed: true})
	_, err = r.db.Exec("PRAGMA user_version=99")
	must(t, err)
	must(t, s.Close())
	s = open(t, state)
	if _, err := s.Resume(ctx, r.ID(), r.Root()); !errors.Is(err, ErrState) {
		t.Fatalf("future schema opened: %v", err)
	}
	db, err := sql.Open("sqlite", s.path(r.ID()))
	must(t, err)
	defer db.Close()
	must(t, db.QueryRow("PRAGMA user_version").Scan(&version))
	if version != 99 {
		t.Fatal("future schema overwritten")
	}
}

func TestMissingAndSwappedDatabases(t *testing.T) {
	state := temp(t)
	s := open(t, state)
	a, b := register(t, s, plain(t)), register(t, s, plain(t))
	seed(t, a)
	must(t, s.Close())
	must(t, os.Rename(s.path(a.ID()), s.path(b.ID())))
	s = open(t, state)
	for _, r := range []*Registration{a, b} {
		if _, err := s.Resume(t.Context(), r.ID(), r.Root()); !errors.Is(err, ErrState) {
			t.Fatalf("unsafe resume: %v", err)
		}
	}
	if _, err := os.Stat(s.path(a.ID())); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing history recreated")
	}
}

func TestLockedCatalogCannotReviveReplacedRoot(t *testing.T) {
	ctx := t.Context()
	state := temp(t)
	s := open(t, state)
	r := register(t, s, plain(t))
	healthy := register(t, s, plain(t))
	sub, err := r.Subscribe(ctx, snapshot(t, r).Cursor)
	must(t, err)

	lock, err := sql.Open("sqlite", filepath.Join(state, "registry.sqlite"))
	must(t, err)
	defer lock.Close()
	lock.SetMaxOpenConns(1)
	_, err = lock.Exec("BEGIN IMMEDIATE")
	must(t, err)
	parked := r.Root() + "-parked"
	must(t, os.Rename(r.Root(), parked))
	must(t, os.CopyFS(r.Root(), os.DirFS(parked)))
	if _, err := r.Snapshot(ctx); !errors.Is(err, ErrScope) {
		t.Fatalf("replacement not rejected: %v", err)
	}
	assertClosed(t, r.Done())
	assertClosed(t, sub.Changed)
	seed(t, healthy)
	must(t, os.Rename(r.Root(), r.Root()+"-copy"))
	must(t, os.Rename(parked, r.Root()))
	must(t, s.Close()) // Keep the catalog locked even through shutdown.
	s = open(t, state)
	if got, err := s.Resume(ctx, r.ID(), r.Root()); got != nil || !errors.Is(err, ErrScope) {
		t.Fatalf("busy registry revived a retired grant: %v", err)
	}
	healthy = resume(t, s, healthy.ID(), healthy.Root())
	wantPosition(t, healthy, "pyramid.core", "p1")
	must(t, s.Close())
	_, err = lock.Exec("ROLLBACK")
	must(t, err)
	must(t, lock.Close())

	s = open(t, state)
	if got, err := s.Resume(ctx, r.ID(), r.Root()); got != nil || !errors.Is(err, ErrScope) {
		t.Fatalf("restored checkout revived a retired grant: %v", err)
	}
	must(t, s.Delete(ctx, r.ID()))
	if register(t, s, r.project).ID() == r.ID() {
		t.Fatal("re-enrollment reused the replaced grant")
	}
	healthy = resume(t, s, healthy.ID(), healthy.Root())
	wantPosition(t, healthy, "pyramid.core", "p1")
}
