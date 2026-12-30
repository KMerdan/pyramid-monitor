package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// layouts returns a plain checkout, one inside another repository and a linked
// worktree, each with the paths below that Git and the check of it depend on.
// No two of them share a repository.
func layouts(t *testing.T) map[string]struct {
	Project
	parts []string
} {
	t.Helper()
	main, _ := worktrees(t)
	_, linked := worktrees(t)
	outer, _ := worktrees(t)
	nested := Project{Root: filepath.Join(outer.Root, "inner"), Metadata: ".project"}
	git(t, main.Root, "clone", "--no-local", main.Root, nested.Root)
	return map[string]struct {
		Project
		parts []string
	}{
		"regular": {main, []string{".git", ".git/HEAD", ".git/config", ".git/objects", ".git/refs"}},
		"nested":  {nested, []string{".git", ".git/HEAD", ".git/config", ".git/objects", ".git/refs"}},
		"linked": {linked, []string{".git", "../main/.git", "../main/.git/config", "../main/.git/objects", "../main/.git/refs", "../main/.git/worktrees",
			"../main/.git/worktrees/linked", "../main/.git/worktrees/linked/HEAD", "../main/.git/worktrees/linked/commondir"}},
	}
}

func unsure(err error) bool {
	return err != nil && (errors.Is(err, ErrAccess) || errors.Is(err, ErrUnsure)) && !errors.Is(err, ErrScope) && !errors.Is(err, ErrState)
}

// alive checks that a grant is still good, also for a service that starts anew.
func alive(t *testing.T, s *Store, r *Registration) {
	t.Helper()
	if err := r.Readable(t.Context()); err != nil {
		t.Fatalf("no access again: %v", err)
	}
	fresh := &Store{dir: s.dir, catalog: s.catalog, live: map[string]*Registration{}}
	again, err := fresh.Resume(t.Context(), r.ID(), r.Root())
	if err != nil {
		t.Fatalf("a restarted service lost the grant: %v", err)
	}
	must(t, again.stop())
}

// Git fails for want of a permission that is back before anybody can look why.
// It then speaks of no repository, or of the one around. Neither ends a grant.
// The script makes this happen every time instead of once in a while.
func TestDenialOverWhenGitEnds(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	script := filepath.Join(temp(t), "git")
	must(t, os.WriteFile(script, []byte(`#!/bin/sh
if /bin/mv "$0.next" "$0.met" 2>/dev/null; then
	{ read -r mode; read -r path; } < "$0.met"
	/bin/chmod 0 "$path"
	/usr/bin/git "$@"
	code=$?
	/bin/chmod "$mode" "$path"
	exit $code
fi
exec /usr/bin/git "$@"
`), 0700))
	system := gitPath
	gitPath = script
	t.Cleanup(func() { gitPath = system })
	s := open(t, temp(t))
	for name, layout := range layouts(t) {
		r := register(t, s, layout.Project)
		for _, part := range layout.parts {
			path, count := filepath.Join(r.Root(), part), r.Denials()
			info, err := os.Lstat(path)
			must(t, err)
			t.Cleanup(func() { os.Chmod(path, info.Mode()) })
			must(t, os.WriteFile(script+".next", fmt.Appendf(nil, "%o\n%s\n", info.Mode().Perm(), path), 0600))
			err = r.Check(t.Context())
			if _, unmet := os.Lstat(script + ".next"); unmet == nil {
				t.Fatal("no Git process met the denial")
			}
			if !unsure(err) || r.Denials() != count+1 {
				t.Fatalf("%s: a denial of %s during the check gave %v and %d denials", name, part, err, r.Denials()-count)
			}
			alive(t, s, r)
		}
	}
}

// The same without any help, as with several clients that keep asking.
func TestDenialsDuringManyChecks(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	s := open(t, temp(t))
	var start, all sync.WaitGroup
	start.Add(1)
	for name, layout := range layouts(t) {
		r := register(t, s, layout.Project)
		modes := map[string]os.FileMode{}
		for _, part := range layout.parts {
			path := filepath.Join(r.Root(), part)
			info, err := os.Lstat(path)
			must(t, err)
			modes[path] = info.Mode()
			t.Cleanup(func() { os.Chmod(path, info.Mode()) })
		}
		all.Go(func() {
			start.Wait()
			end := make(chan struct{})
			var clients sync.WaitGroup
			defer clients.Wait()
			defer close(end)
			for range 4 {
				clients.Go(func() {
					for {
						select {
						case <-end:
							return
						default:
							r.Check(t.Context())
						}
					}
				})
			}
			for path, mode := range modes {
				for turn := range 15 {
					if err := errors.Join(os.Chmod(path, 0), pause(turn), os.Chmod(path, mode), pause(turn)); err != nil {
						t.Error(err)
						return
					}
					select {
					case <-r.Done():
						t.Errorf("%s: lost the grant in turn %d of %s", name, turn+1, path)
						return
					default:
					}
				}
			}
		})
	}
	start.Done()
	all.Wait()
	if t.Failed() {
		return
	}
	for _, r := range s.live {
		if r.Denials() == 0 {
			t.Error("no client was ever denied")
		}
		alive(t, s, r)
	}
}

func pause(turn int) error {
	time.Sleep(time.Duration(5+turn*7%20) * time.Millisecond)
	return nil
}

// A repository can be damaged, empty for a moment or set up for another place.
// Its own directories are still those that were registered.
func TestUnconfirmedCheckoutKeepsTheGrant(t *testing.T) {
	s := open(t, temp(t))
	park := func(name string) func(string) {
		return func(root string) { must(t, os.Rename(filepath.Join(root, name), filepath.Join(root, name+"-parked"))) }
	}
	put := func(name, text string) func(string) {
		return func(root string) { must(t, os.WriteFile(filepath.Join(root, name), []byte(text), 0600)) }
	}
	const record = "../main/.git/worktrees/linked/"
	broken := map[string]func(string){"HEAD missing": park(".git/HEAD"), "HEAD damaged": put(".git/HEAD", "nothing"), "HEAD empty": put(".git/HEAD", ""),
		"config damaged": put(".git/config", "[core\nbroken"), "no objects": park(".git/objects"), "no refs": park(".git/refs"),
		"elsewhere": put(".git/config", "[core]\nrepositoryformatversion = 0\nworktree = /private/var/empty\n"), "bare": put(".git/config", "[core]\nrepositoryformatversion = 0\nbare = true\n")}
	for name, layout := range layouts(t) {
		r := register(t, s, layout.Project)
		cases := broken
		if name == "linked" {
			cases = map[string]func(string){"empty link": put(".git", ""), "damaged link": put(".git", "nothing"), "empty back link": put(record+"gitdir", ""),
				"HEAD missing": park(record + "HEAD"), "HEAD damaged": put(record+"HEAD", "nothing"), "no common": park(record + "commondir"), "empty common": put(record+"commondir", ""),
				"config damaged": put("../main/.git/config", "[core\nbroken"), "no objects": park("../main/.git/objects")}
		}
		for trouble, act := range cases {
			repository := filepath.Join(r.Root(), ".git")
			if name == "linked" {
				repository = filepath.Join(r.Root(), "../main/.git")
			}
			saved := map[string][]byte{}
			for _, file := range []string{".git/HEAD", ".git/config", ".git", record + "gitdir", record + "HEAD", record + "commondir", "../main/.git/config"} {
				if data, err := os.ReadFile(filepath.Join(r.Root(), file)); err == nil {
					saved[file] = data
				}
			}
			count := r.Denials()
			act(r.Root())
			for range 3 { // not a matter of trying often enough
				if err := r.Check(t.Context()); !errors.Is(err, ErrUnsure) || !unsure(err) {
					t.Fatalf("%s: %s gave %v", name, trouble, err)
				}
			}
			if r.Denials() != count+3 {
				t.Fatalf("%s: %s kept earlier readings", name, trouble)
			}
			for _, dir := range []string{"", "worktrees/linked"} {
				parked, err := filepath.Glob(filepath.Join(repository, dir, "*-parked"))
				must(t, err)
				for _, path := range parked {
					must(t, os.Rename(path, path[:len(path)-len("-parked")]))
				}
			}
			for file, data := range saved {
				must(t, os.WriteFile(filepath.Join(r.Root(), file), data, 0600))
			}
			alive(t, s, r)
		}
	}
}

// A Git that hangs confirms nothing either, and a denial can hide behind that.
// The links between a worktree and its repository speak for themselves.
func TestSilentGit(t *testing.T) {
	s := open(t, temp(t))
	var grants, redirected []*Registration
	for _, layout := range layouts(t) {
		grants = append(grants, register(t, s, layout.Project))
	}
	for range 2 {
		_, linked := worktrees(t)
		redirected = append(redirected, register(t, s, linked))
	}
	elsewhere := filepath.Join(temp(t), "elsewhere")
	git(t, filepath.Dir(elsewhere), "init", elsewhere)
	must(t, os.WriteFile(filepath.Join(redirected[0].Root(), ".git"), []byte("gitdir: "+elsewhere+"/.git/worktrees/other\n"), 0600))
	must(t, os.WriteFile(filepath.Join(redirected[1].Root(), "../main/.git/worktrees/linked/commondir"), []byte(elsewhere+"/.git\n"), 0600))

	script := filepath.Join(temp(t), "git")
	must(t, os.WriteFile(script, []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0700))
	system := gitPath
	gitPath = script
	t.Cleanup(func() { gitPath = system })
	var all sync.WaitGroup
	for _, r := range grants {
		all.Go(func() {
			count := r.Denials()
			if err := r.Check(t.Context()); !errors.Is(err, ErrUnsure) || !unsure(err) || r.Denials() != count+1 {
				t.Errorf("%s: %v and %d denials", r.Root(), err, r.Denials()-count)
			}
		})
	}
	for i, r := range redirected {
		all.Go(func() {
			if err := r.Check(t.Context()); !errors.Is(err, ErrScope) {
				t.Errorf("link %d to another repository: %v", i, err)
			}
		})
	}
	all.Wait()
	gitPath = system
	for _, r := range grants {
		alive(t, s, r)
	}
}

// A client can leave or run out of time while Git works. That alone takes no
// reading away from the others, but what Git meets then does.
func TestCallerLeavesDuringCheck(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	s := open(t, temp(t))
	main, _ := worktrees(t)
	r := register(t, s, main)
	head := filepath.Join(r.Root(), ".git/HEAD")
	script := filepath.Join(temp(t), "git")
	system := gitPath
	gitPath = script
	t.Cleanup(func() { gitPath = system; os.Chmod(head, 0600) })
	for _, test := range []struct {
		text    string
		denials uint64
	}{
		{`/bin/sleep .2; exec /usr/bin/git "$@"`, 0},
		{fmt.Sprintf(`/bin/chmod 0 "%[1]s"; /bin/sleep .2; /usr/bin/git "$@"; code=$?; /bin/chmod 600 "%[1]s"; exit $code`, head), 1},
	} {
		must(t, os.WriteFile(script, []byte("#!/bin/sh\n"+test.text+"\n"), 0700))
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		count := r.Denials()
		err := r.Check(ctx)
		cancel()
		if r.Denials() != count+test.denials || test.denials > 0 && !unsure(err) || test.denials == 0 && err != context.DeadlineExceeded {
			t.Errorf("%s: %v and %d denials", test.text, err, r.Denials()-count)
		}
	}
	gitPath = system
	alive(t, s, r)
}

// Another directory in the place of a registered one ends the grant at once,
// whether or not it can be read and whatever Git says about it. The original
// does not revive the grant when it returns.
func TestReplacedPartsEndTheGrant(t *testing.T) {
	ctx := t.Context()
	s := open(t, temp(t))
	list := map[string][]string{"regular": {"", ".project", ".git"}, "nested": {"", ".project", ".git"}, "linked": {"", ".project", "../main/.git", "../main/.git/worktrees/linked"}}
	for name, layout := range layouts(t) {
		for _, part := range list[name] {
			for _, kind := range []string{"readable", "denied", "damaged"} {
				if kind == "denied" && os.Geteuid() == 0 || kind == "damaged" && (part == "" || part == ".project") {
					continue
				}
				r := register(t, s, layout.Project)
				path := filepath.Join(r.Root(), part)
				must(t, os.Rename(path, path+"-parked"))
				must(t, os.CopyFS(path, os.DirFS(path+"-parked")))
				switch kind {
				case "denied":
					must(t, os.Chmod(path, 0))
				case "damaged":
					must(t, os.Remove(filepath.Join(path, "HEAD")))
				}
				err := r.Check(ctx)
				must(t, os.Chmod(path, 0700))
				if !errors.Is(err, ErrScope) {
					t.Fatalf("%s: a %s copy of %q gave %v", name, kind, part, err)
				}
				assertClosed(t, r.Done())
				must(t, os.RemoveAll(path))
				must(t, os.Rename(path+"-parked", path))
				if err := r.Check(ctx); !errors.Is(err, ErrScope) {
					t.Fatalf("%s: the returned %q gave %v", name, part, err)
				}
				if _, err := s.Resume(ctx, r.ID(), r.Root()); !errors.Is(err, ErrScope) {
					t.Fatalf("%s: the returned %q revived the grant: %v", name, part, err)
				}
			}
		}
	}
}

// The links between a worktree and its repository name each other. One that
// names something else ends the grant even while Git cannot be asked.
func TestRedirectedLinksEndTheGrant(t *testing.T) {
	const record = "../main/.git/worktrees/linked/"
	for name, act := range map[string]func(main, root, other string) error{
		"link to another worktree": func(main, root, other string) error {
			return os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+main+"/.git/worktrees/other\n"), 0600)
		},
		"link to no worktree": func(main, root, _ string) error {
			return os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+main+"/.git\n"), 0600)
		},
		"link to nothing": func(main, root, _ string) error {
			return os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+main+"/.git/worktrees/gone\n"), 0600)
		},
		"back link to another worktree": func(_, root, other string) error {
			return os.WriteFile(filepath.Join(root, record+"gitdir"), []byte(other+"/.git\n"), 0600)
		},
		"no back link": func(_, root, _ string) error { return os.Remove(filepath.Join(root, record+"gitdir")) },
		"no record":    func(_, root, _ string) error { return os.RemoveAll(filepath.Join(root, record)) },
		"no link":      func(_, root, _ string) error { return os.Remove(filepath.Join(root, ".git")) },
		"directory instead": func(_, root, _ string) error {
			return errors.Join(os.Remove(filepath.Join(root, ".git")), os.Mkdir(filepath.Join(root, ".git"), 0700))
		},
		"symbolic link instead": func(main, root, _ string) error {
			return errors.Join(os.Remove(filepath.Join(root, ".git")), os.Symlink(main+"/.git", filepath.Join(root, ".git")))
		},
		"record of another repository": func(_, root, other string) error {
			elsewhere := filepath.Join(filepath.Dir(root), "elsewhere")
			git(t, filepath.Dir(root), "init", elsewhere)
			return os.WriteFile(filepath.Join(root, record+"commondir"), []byte(elsewhere+"/.git\n"), 0600)
		},
	} {
		for _, refusing := range []bool{false, true} {
			main, linked := worktrees(t)
			other := filepath.Join(filepath.Dir(main.Root), "other")
			git(t, main.Root, "worktree", "add", "-b", "other", other)
			s := open(t, temp(t))
			r := register(t, s, linked)
			must(t, act(main.Root, r.Root(), other))
			if refusing {
				must(t, os.WriteFile(filepath.Join(main.Root, ".git/config"), []byte("[core\nbroken"), 0600))
			}
			if err := r.Check(t.Context()); !errors.Is(err, ErrScope) {
				t.Errorf("%s, with a Git that refuses %t: %v", name, refusing, err)
				continue
			}
			assertClosed(t, r.Done())
		}
	}
}

// Looking for a repository above a plain project and for an earlier end of a
// grant can be denied as well.
func TestDeniedLookups(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	base := temp(t)
	inner := filepath.Join(base, "parent/project")
	must(t, os.MkdirAll(inner, 0700))
	must(t, outsideGit(inner))
	must(t, os.Chmod(filepath.Dir(inner), 0))
	denied := outsideGit(inner)
	must(t, os.Chmod(filepath.Dir(inner), 0700))
	must(t, os.Mkdir(filepath.Join(base, ".git"), 0700))
	if found := outsideGit(inner); denied != ErrAccess || found != ErrScope {
		t.Fatalf("a denied parent gave %v, a repository %v", denied, found)
	}

	state := temp(t)
	s := open(t, state)
	r := register(t, s, plain(t))
	must(t, os.Chmod(state, 0))
	retired, err := s.pendingRetirement(r.ID())
	must(t, os.Chmod(state, 0700))
	if retired || err != ErrState {
		t.Fatalf("a denied lookup gave %t, %v", retired, err)
	}
	alive(t, s, r)
}
