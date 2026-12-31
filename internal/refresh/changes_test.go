package refresh

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// A dirty name alone cannot identify a revision, and a clean name in a
// generated directory can still be a tracked fixture.
func TestGitCandidates(t *testing.T) {
	db, base := fixture(t)
	root := filepath.Join(base, "project")
	fixturePath := filepath.Join(root, "test/node_modules/sample/index.js")
	put(t, fixturePath, "one")
	put(t, filepath.Join(root, ".gitignore"), "logs/\n")
	git(t, root, "init", "-q", "--template=", "--initial-branch=main")
	git(t, root, "add", ".")
	git(t, root, "commit", "-qm", "base")
	reg, err := db.Register(t.Context(), store.Project{Root: root})
	must(t, err)
	s := pool[Changes](t, Config{Interval: time.Hour, PollOnly: true})
	h, err := s.Add(reg, Inputs{}, func(_ context.Context, c Changes, _ *Changes) (Changes, error) { return c, nil })
	must(t, err)
	last := get(t, h)
	check := func(want bool) {
		t.Helper()
		h.Hint()
		settled(t, s, 0)
		got := get(t, h)
		if got.Stale || (got.Cursor != last.Cursor) != want || want && !got.Value.Source {
			t.Fatalf("source update=%t, expected %t, stale=%t, changes %+v", got.Cursor != last.Cursor, want, got.Stale, got.Value)
		}
		last = got
	}
	for _, name := range []string{"logs", "node_modules", "pkg/.venv", "src/__pycache__", "crate/target", "pkg/.pytest_cache"} {
		put(t, filepath.Join(root, name, strings.Repeat("sub/", 70), "write"), "ignored")
	}
	check(false)
	put(t, fixturePath, "two")
	check(true)
	old, err := os.Stat(fixturePath)
	must(t, err)
	put(t, fixturePath, "new")
	must(t, os.Chtimes(fixturePath, old.ModTime(), old.ModTime()))
	check(true)
	git(t, root, "add", "test")
	check(false) // same file bytes, now staged
	put(t, fixturePath, "end")
	check(true)
	fresh := filepath.Join(root, "src", "odd\tname\n.go")
	put(t, fresh, "v1")
	check(true)
	put(t, fresh, "v2")
	check(true)
	must(t, os.Remove(fresh))
	check(true)
	must(t, os.Remove(fixturePath))
	check(true)
	git(t, root, "restore", "--staged", "--worktree", "test")
	check(true)
	check(false)

	// Reading a checkout must not invoke a configured clean filter.
	put(t, filepath.Join(root, ".gitattributes"), "*.js filter=fixture\n")
	git(t, root, "config", "filter.fixture.clean", "touch filter-ran && cat")
	put(t, fixturePath, "other")
	check(true)
	put(t, fixturePath, "again")
	check(true)
	if _, err := os.Stat(filepath.Join(root, "filter-ran")); !os.IsNotExist(err) {
		t.Fatal("Git ran the worktree filter")
	}
	check(false)
}

func TestIgnoredProofInputs(t *testing.T) {
	w := watch54(t, false)
	put(t, filepath.Join(w.root, ".gitignore"), "private/\n")
	put(t, filepath.Join(w.meta, "plan.json"), `{"schema_version":2,"nodes":[
     {"selection":"primary","required_evidence":[{"verification":{"inputs":["private/a","private/gold/*.json","private/tree","private/node_modules/p/named","**/*.md","../outside"]}}]},
     {"selection":"alternative","required_evidence":[{"verification":{"inputs":["private/unused"]}}]}]}`)
	s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
	reads := 0
	h, err := s.Add(w.reg, w.in, func(_ context.Context, _ Changes, _ *int) (int, error) { reads++; return reads, nil })
	must(t, err)
	last := get(t, h)
	for _, step := range []struct {
		name, value string
		want        bool
	}{
		{"unused", "skip", false}, {"notes.md", "skip", false}, {"a", "old", true}, {"a", "new", true},
		{"gold/one.json", "data", true}, {"gold/unrelated.csv", "other", false}, {"tree/sub/input", "data", true}, {"a", "", true},
		{"tree/node_modules/pkg/file", "skip", false}, {"node_modules/p/named", "explicit", true},
	} {
		file := filepath.Join(w.root, "private", step.name)
		if step.value == "" {
			must(t, os.Remove(file))
		} else {
			put(t, file, step.value)
		}
		h.Hint()
		settled(t, s, 0)
		got := get(t, h)
		if got.Stale || (got.Cursor != last.Cursor) != step.want {
			t.Fatalf("unexpected refresh for %s: %d -> %d", step.name, last.Value, got.Value)
		}
		last = got
	}
}

// A continuous writer must not keep the worker spinning on a reading
// which can never be published. A fresh hint after quiescence recovers.
func TestSourceChangesDuringEveryRead(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	source := filepath.Join(reg.Root(), "work")
	s := pool[int](t, Config{PollOnly: true, Interval: time.Hour})
	reads := 0
	h, err := s.Add(reg, Inputs{}, func(_ context.Context, _ Changes, _ *int) (int, error) {
		reads++
		if reads <= hasty+1 {
			return reads, os.WriteFile(source, []byte(strconv.Itoa(reads)), 0600)
		}
		return reads, nil
	})
	must(t, err)
	settled(t, s, 0)
	if _, err := h.Snapshot(t.Context()); err != ErrUnavailable || reads != hasty+1 {
		t.Fatalf("%d reads, %v", reads, err)
	}
	h.Hint()
	settled(t, s, 0)
	if snap := get(t, h); snap.Value != hasty+2 || snap.Stale {
		t.Fatal("did not recover after writes stopped")
	}
}

func TestUsageOnlySkipsWorktree(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	s := pool[int](t, Config{PollOnly: true, Interval: time.Hour})
	in := Inputs{UsageOnly: true, MeterDir: filepath.Join(base, "counters")}
	h, err := s.Add(reg, in, func(_ context.Context, _ Changes, _ *int) (int, error) { return 1, nil })
	must(t, err)
	first := get(t, h)
	put(t, filepath.Join(reg.Root(), strings.Repeat("sub/", 70), "irrelevant"), "one")
	h.Hint()
	settled(t, s, 0)
	if get(t, h) != first {
		t.Fatal("usage-only subscription invalidated by project data")
	}
	put(t, filepath.Join(in.MeterDir, "reading"), "two")
	h.Hint()
	settled(t, s, 0)
	if got := get(t, h); got.Stale || got.Cursor == first.Cursor {
		t.Fatal("meter update missed")
	}
}
