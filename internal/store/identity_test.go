package store

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", args...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=test@example.invalid"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func worktrees(t *testing.T) (Project, Project) {
	t.Helper()
	base := temp(t)
	a, b := Project{Root: filepath.Join(base, "main"), Metadata: ".project"}, Project{Root: filepath.Join(base, "linked"), Metadata: ".project"}
	git(t, base, "init", "--initial-branch=main", a.Root)
	must(t, os.Mkdir(filepath.Join(a.Root, a.Metadata), 0700))
	must(t, os.WriteFile(filepath.Join(a.Root, a.Metadata, "plan"), []byte("PLAN-001"), 0600))
	git(t, a.Root, "add", ".project/plan")
	git(t, a.Root, "commit", "-m", "Synthetic plan")
	git(t, a.Root, "worktree", "add", "-b", "linked", b.Root)
	return a, b
}

func TestPathReuseSameCommitAndPlan(t *testing.T) {
	ctx := t.Context()
	root, _ := worktrees(t)
	state := temp(t)
	s := open(t, state)
	a := register(t, s, root)
	sub, err := a.Subscribe(ctx, snapshot(t, a).Cursor)
	must(t, err)
	parked := root.Root + "-parked"
	must(t, os.Rename(root.Root, parked))
	git(t, filepath.Dir(root.Root), "clone", "--no-local", parked, root.Root)
	if git(t, parked, "rev-parse", "HEAD") != git(t, root.Root, "rev-parse", "HEAD") {
		t.Fatal("fixture commits differ")
	}
	if _, err := a.Snapshot(ctx); !errors.Is(err, ErrScope) {
		t.Fatalf("copy inherited grant: %v", err)
	}
	assertClosed(t, a.Done())
	assertClosed(t, sub.Changed)
	b := register(t, s, root)
	must(t, os.Rename(root.Root, root.Root+"-copy"))
	must(t, os.Rename(parked, root.Root))
	a2 := register(t, s, root)
	if a.ID() == a2.ID() || b.ID() == a2.ID() || a.ID() == b.ID() {
		t.Fatal("ABA grant reuse")
	}
	assertClosed(t, b.Done())
	must(t, s.Close())
	s = open(t, state)
	for _, old := range []string{a.ID(), b.ID()} {
		if _, err := s.Resume(ctx, old, root.Root); !errors.Is(err, ErrScope) {
			t.Fatalf("stale grant survived restart: %v", err)
		}
	}
	active, err := s.Resume(ctx, a2.ID(), root.Root)
	must(t, err)
	must(t, s.Revoke(ctx, a.ID()))
	must(t, s.Delete(ctx, b.ID()))
	must(t, active.Check(ctx))
}

func TestLinkedMoveAndCopiedPointer(t *testing.T) {
	ctx := t.Context()
	first, linked := worktrees(t)
	s := open(t, temp(t))
	a, b := register(t, s, first), register(t, s, linked)
	copyRoot := filepath.Join(filepath.Dir(linked.Root), "copied")
	must(t, os.CopyFS(copyRoot, os.DirFS(linked.Root)))
	if _, err := s.Register(ctx, Project{Root: copyRoot}); !errors.Is(err, ErrScope) {
		t.Fatalf("copied backlink: %v", err)
	}
	if _, err := s.Resume(ctx, b.ID(), copyRoot); !errors.Is(err, ErrScope) {
		t.Fatalf("copied authorization: %v", err)
	}
	moved := linked
	moved.Root += "-moved"
	git(t, first.Root, "worktree", "move", linked.Root, moved.Root)
	if _, err := s.Resume(ctx, b.ID(), moved.Root); !errors.Is(err, ErrScope) {
		t.Fatalf("moved authorization: %v", err)
	}
	c := register(t, s, moved)
	if c.ID() == b.ID() {
		t.Fatal("move transferred the grant")
	}
	assertClosed(t, b.Done())
	must(t, s.Delete(ctx, b.ID()))
	must(t, a.Check(ctx))
	must(t, c.Check(ctx))
}

func TestNoDiscoveryRedirectOrPlainCopy(t *testing.T) {
	ctx := t.Context()
	p := plain(t)
	must(t, os.WriteFile(filepath.Join(p.Root, p.Metadata, "plan"), []byte("PLAN-001"), 0600))
	home := temp(t)
	t.Setenv("HOME", home)
	must(t, os.WriteFile(filepath.Join(home, "inventory.json"), []byte(`{"worktrees":["`+p.Root+`"]}`), 0600))
	s := open(t, temp(t))
	var count int
	must(t, s.catalog.QueryRow("SELECT count(*) FROM grants").Scan(&count))
	if count != 0 {
		t.Fatal("implicit grant")
	}
	for _, bad := range []Project{
		{}, {Root: p.Root}, {Root: p.Root, Plain: true}, {Root: p.Root, Plain: true, Metadata: ".."},
		{Root: p.Root, Plain: true, Metadata: ".project/plan"},
	} {
		if _, err := s.Register(ctx, bad); !errors.Is(err, ErrScope) {
			t.Fatalf("invalid grant: %v", err)
		}
	}
	r := register(t, s, p)
	dst := filepath.Join(temp(t), "restore")
	must(t, os.CopyFS(dst, os.DirFS(p.Root)))
	if _, err := s.Resume(ctx, r.ID(), dst); !errors.Is(err, ErrScope) {
		t.Fatal("byte copy inherited permission")
	}
	other := register(t, s, Project{Root: dst, Plain: true, Metadata: p.Metadata})
	dir := filepath.Join(p.Root, p.Metadata)
	must(t, os.Rename(dir, dir+".old"))
	must(t, os.Symlink(filepath.Join(dst, p.Metadata), dir))
	if _, err := r.History(ctx, 0, 1); !errors.Is(err, ErrScope) {
		t.Fatal("redirected metadata")
	}
	if _, err := s.Register(ctx, p); !errors.Is(err, ErrScope) {
		t.Fatal("symlinked metadata registration")
	}
	must(t, os.Remove(dir))
	must(t, os.CopyFS(dir, os.DirFS(filepath.Join(dst, p.Metadata))))
	fresh := register(t, s, p)
	if fresh.ID() == r.ID() || fresh.ID() == other.ID() {
		t.Fatal("restore reused a grant")
	}
	must(t, other.Check(ctx))
}

func TestPrivateStorageBoundary(t *testing.T) {
	ctx := t.Context()
	first, _ := worktrees(t)
	under := filepath.Join(first.Root, "private")
	must(t, os.Mkdir(under, 0700))
	dir := temp(t)
	alias := filepath.Join(dir, "alias")
	must(t, os.Symlink(under, alias))
	for _, bad := range []string{under, alias, "relative"} {
		if s, err := Open(ctx, bad); !errors.Is(err, ErrState) {
			t.Fatalf("unsafe directory %+v %v", s, err)
		}
	}
	if entries, err := os.ReadDir(under); err != nil || len(entries) != 0 {
		t.Fatal("state leaked inside a checkout")
	}
	if _, err := os.Stat(filepath.Join(first.Root, ".git", "index.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source mutation")
	}
	must(t, os.Chmod(dir, 0755))
	if _, err := Open(ctx, dir); !errors.Is(err, ErrState) {
		t.Fatal("group-readable state")
	}
	must(t, os.Chmod(dir, 0700))
	must(t, os.Symlink(filepath.Join(under, "db"), filepath.Join(dir, "registry.sqlite")))
	if _, err := Open(ctx, dir); !errors.Is(err, ErrState) {
		t.Fatal("redirected database")
	}
	state := filepath.Join(temp(t), "monitor ?#%")
	must(t, os.Mkdir(state, 0700))
	s := open(t, state)
	if _, err := Open(ctx, state); !errors.Is(err, ErrState) {
		t.Fatal("two service owners")
	}
	if _, err := s.Register(ctx, Project{Root: under}); !errors.Is(err, ErrScope) {
		t.Fatal("fell back to parent repo")
	}
	if _, err := s.Register(ctx, Project{Root: first.Root, Plain: true, Metadata: first.Metadata}); !errors.Is(err, ErrScope) {
		t.Fatal("plain fallback inside Git")
	}
	r := register(t, s, first)
	if _, err := os.Stat(s.path(r.ID())); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, r.ID()); !errors.Is(err, ErrActive) {
		t.Fatal("deleted active grant")
	}
}

func TestReplacedStateAndMissingRoot(t *testing.T) {
	ctx := t.Context()
	parent := temp(t)
	state := filepath.Join(parent, "state")
	must(t, os.Mkdir(state, 0700))
	s := open(t, state)
	r := register(t, s, plain(t))
	must(t, os.Rename(state, state+".old"))
	must(t, os.Mkdir(state, 0700))
	if _, err := r.Commit(ctx, Batch{Source: "ci", Next: "p1"}); !errors.Is(err, ErrState) {
		t.Fatalf("replaced state write: %v", err)
	}
	if _, err := s.Register(ctx, plain(t)); !errors.Is(err, ErrState) {
		t.Fatalf("replaced state enrollment: %v", err)
	}
	entries, err := os.ReadDir(state)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("state written in a replacement directory")
	}
	must(t, os.Remove(state))
	must(t, os.Rename(state+".old", state))
	must(t, os.Rename(r.Root(), r.Root()+".moved"))
	if got, err := s.Resume(ctx, r.ID(), r.Root()); got != nil || !errors.Is(err, ErrScope) {
		t.Fatalf("missing root grant: %v", err)
	}
	assertClosed(t, r.Done())
	must(t, os.Rename(r.Root()+".moved", r.Root()))
	if _, err := s.Resume(ctx, r.ID(), r.Root()); !errors.Is(err, ErrScope) {
		t.Fatal("stale scope returned after move")
	}
}

func TestResumeVerifiesRecordedRootOnMismatch(t *testing.T) {
	ctx := t.Context()
	main, linked := worktrees(t)
	state := temp(t)
	s := open(t, state)
	registered := register(t, s, linked)
	// An unrelated request must not revoke a physically healthy checkout.
	if got, err := s.Resume(ctx, registered.ID(), main.Root); got != nil || !errors.Is(err, ErrScope) {
		t.Fatalf("wrong-root request: %v", err)
	}
	must(t, registered.Check(ctx))
	must(t, s.Close())
	s = open(t, state) // Even a cold grant must be retired on a detected move.
	moved := linked.Root + "-moved"
	git(t, main.Root, "worktree", "move", linked.Root, moved)
	if got, err := s.Resume(ctx, registered.ID(), moved); got != nil || !errors.Is(err, ErrScope) {
		t.Fatalf("moved-root request: %v", err)
	}
	git(t, main.Root, "worktree", "move", moved, linked.Root)
	must(t, s.Close())
	s = open(t, state)
	if got, err := s.Resume(ctx, registered.ID(), linked.Root); got != nil || !errors.Is(err, ErrScope) {
		t.Fatalf("move back revived the original grant: %v", err)
	}
	if register(t, s, linked).ID() == registered.ID() {
		t.Fatal("re-enrollment reused the moved grant")
	}
}

// Losing access for a while is not a replacement. Deny every use meanwhile,
// then accept only the checkout that was registered.
func TestDeniedAccessKeepsTheGrant(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	ctx := t.Context()
	main, linked := worktrees(t)
	state := temp(t)
	s := open(t, state)
	a, b := register(t, s, main), register(t, s, linked)
	sub, err := b.Subscribe(ctx, snapshot(t, b).Cursor)
	must(t, err)
	admin := git(t, linked.Root, "rev-parse", "--absolute-git-dir")
	for _, test := range []struct {
		path   string
		grants []*Registration
	}{
		{filepath.Dir(main.Root), []*Registration{a, b}},
		{main.Root, []*Registration{a, b}},
		{linked.Root, []*Registration{b}},
		{filepath.Join(main.Root, ".git"), []*Registration{a, b}},
		{filepath.Join(linked.Root, ".git"), []*Registration{b}},
		{admin, []*Registration{b}},
		{filepath.Join(admin, "gitdir"), []*Registration{b}},
		// Git calls a repository that it cannot read "not a repository".
		{filepath.Join(main.Root, ".git/HEAD"), []*Registration{a}},
		{filepath.Join(main.Root, ".git/config"), []*Registration{a, b}},
		{filepath.Join(main.Root, ".git/objects"), []*Registration{a, b}},
		{filepath.Join(main.Root, ".git/refs"), []*Registration{a, b}},
		{filepath.Join(admin, "HEAD"), []*Registration{b}},
		{filepath.Join(admin, "commondir"), []*Registration{b}},
	} {
		info, err := os.Lstat(test.path)
		must(t, err)
		t.Cleanup(func() { os.Chmod(test.path, info.Mode()) })
		must(t, os.Chmod(test.path, 0))
		for _, r := range test.grants {
			_, readErr := r.Snapshot(ctx)
			_, writeErr := r.Commit(ctx, Batch{Source: "ci", Next: "x"})
			_, resumeErr := s.Resume(ctx, r.ID(), r.Root())
			for _, err := range []error{r.Check(ctx), readErr, writeErr, resumeErr} {
				if err == nil || !errors.Is(err, ErrAccess) {
					t.Fatalf("%s: denied checkout gave %v", test.path, err)
				}
			}
		}
		must(t, os.Chmod(test.path, info.Mode()))
		must(t, a.Check(ctx))
		must(t, b.Check(ctx))
	}
	select {
	case <-sub.Changed:
		t.Fatal("ended a healthy subscription")
	default:
	}

	// The same holds for a start that finds the checkout denied.
	must(t, s.Close())
	s = open(t, state)
	must(t, os.Chmod(main.Root, 0))
	if r, err := s.Resume(ctx, a.ID(), main.Root); r != nil || !errors.Is(err, ErrAccess) {
		t.Fatalf("denied start gave %v", err)
	}
	must(t, os.Chmod(main.Root, 0700))
	r, err := s.Resume(ctx, a.ID(), main.Root)
	must(t, err)

	// A checkout replaced while it was out of sight ends the grant as usual.
	parent := filepath.Dir(main.Root)
	must(t, os.Chmod(parent, 0))
	if err := r.Check(ctx); !errors.Is(err, ErrAccess) {
		t.Fatalf("denied parent gave %v", err)
	}
	must(t, os.Chmod(parent, 0700))
	must(t, os.Rename(main.Root, main.Root+"-parked"))
	git(t, parent, "clone", "--no-local", main.Root+"-parked", main.Root)
	if err := r.Check(ctx); !errors.Is(err, ErrScope) {
		t.Fatalf("replacement gave %v", err)
	}
	assertClosed(t, r.Done())
	// It also does while only the replacement itself is out of sight.
	r = register(t, s, main)
	must(t, os.Rename(main.Root, main.Root+"-again"))
	git(t, parent, "clone", "--no-local", main.Root+"-parked", main.Root)
	must(t, os.Chmod(main.Root, 0))
	t.Cleanup(func() { os.Chmod(main.Root, 0700) })
	if err := r.Check(ctx); !errors.Is(err, ErrScope) {
		t.Fatalf("denied replacement gave %v", err)
	}
	assertClosed(t, r.Done())
}
