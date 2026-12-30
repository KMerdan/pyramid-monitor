package pyramid

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// deny takes a path away from this user until restore runs.
func deny(t *testing.T, path string) (restore func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permissions do not bind root")
	}
	info, err := os.Lstat(path)
	must(t, err)
	restore = func() { must(t, os.Chmod(path, info.Mode())) }
	t.Cleanup(func() { os.Chmod(path, info.Mode()) })
	must(t, os.Chmod(path, 0))
	return restore
}

// Core does not tell a denied file from a damaged one, and an interrupted or
// busy change ends a read before anything opens it. A denial has to show all
// the same, but only for something that a read needs.
func TestDeniedRead(t *testing.T) {
	for name, release := range map[string]func(*testing.T, Config) *trace{"5.3.0": synthetic, "5.4.0": synthetic54, "snapshot": synthetic53s} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := disposable(t)
			cfg.CheckpointDir = filepath.Join(cfg.CheckpointDir, "base") // whose parent holds nothing else
			log := release(t, cfg)
			in := func(name string) string { return filepath.Join(cfg.Root, ".pyramid", name) }
			write(t, in("lock"), "")
			write(t, filepath.Join(cfg.CheckpointDir, "other/one"), "")
			cases := map[string]bool{"": true, "events": true, "history": true, "history/records": true, "handoffs": true}
			for _, file := range []string{"plan.json", "state.json", "baseline.json", "assurance.json", "history/head.json", "history/records/one.json", "handoffs/one.json", "handoffs/one.md", "reports/one.md", "reports/proof-artifacts/one"} {
				write(t, in(file), "{}")
				cases[file] = true
			}
			for _, file := range []string{"graph.json", "ready.json", "history/index.json", "archives/old/plan.json", "model-runs/one.json"} {
				write(t, in(file), "{}")
				cases[file] = false
			}
			cases["project.json"], cases["head.json"], cases["events/ev1.json"] = true, true, true
			cases["lock"] = name != "5.3.0"
			// This plan's checkpoints are elsewhere. Only the newest of each
			// task is opened. The receipts are the reader's own business.
			mine := filepath.Dir(checkpointFile(cfg))
			local, err := filepath.Rel(in(""), mine)
			must(t, err)
			hash := strings.Repeat("ab", 32)
			for file, need := range map[string]bool{filepath.Join(local, hash+".head"): true, filepath.Join(local, hash): false, filepath.Join(local, "../other/"+hash+".head"): false,
				"model-runs/" + hash + ".json": true, "model-runs/" + hash + ".0123456789abcdef.json": true, "model-runs/estimates/" + hash[:32] + ".json": true,
				"model-runs/checks/" + hash + ".json": false, "model-runs/estimates/" + hash + ".json": false} {
				write(t, in(file), "{}")
				cases[file] = need
			}
			write(t, in("plan.json"), `{"plan_id":"PLAN-001","revision":2,"model_policy":{}}`)
			cfg.CollectUsage, log.cfg.CollectUsage = true, true

			r := log.reader()
			good, respond := name != "snapshot", log.respond
			failing := func(string) string { return exit2 + "{}" }
			check := func(path, trouble string, err, want error) {
				t.Helper()
				if cases[path] && err != ErrAccess || !cases[path] && (!errors.Is(err, want) || errors.Is(err, ErrAccess)) {
					t.Errorf("%q while %s gave %v", path, trouble, err)
				}
			}
			read := func() error {
				view, err := r.Read(t.Context(), fixedClock)
				if err != nil && (view.Observations != nil || view.Context.PlanID != "") {
					t.Error("returned a partial reading")
				}
				return err
			}
			for path := range cases {
				restore := deny(t, in(path))
				if !cases[path] && good {
					log.poll(r, 5)
				}
				log.respond = failing
				check(path, "failing", read(), ErrInvalid)
				log.respond = respond
				restore()

				if path == "" || path == "lock" {
					continue
				}
				marker := in(selectionMarker)
				write(t, marker, "{}")
				restore = deny(t, in(path))
				check(path, "interrupted", read(), ErrRecovery)
				_, err := Probe(t.Context(), cfg)
				check(path, "interrupted, probed", err, ErrRecovery)
				_, err = bind(t.Context(), cfg, log.run)
				check(path, "interrupted, bound", err, ErrRecovery)
				// A process that another test just starts may hold it a moment.
				held, err := flock(t, cfg, syscall.LOCK_EX)
				for end := time.Now().Add(5 * time.Second); errors.Is(err, syscall.EWOULDBLOCK) && time.Now().Before(end); held, err = flock(t, cfg, syscall.LOCK_EX) {
					time.Sleep(time.Millisecond)
				}
				must(t, err)
				check(path, "busy", read(), ErrBusy)
				held.Close()
				restore()
				must(t, os.Remove(marker))
			}
			if good {
				log.poll(r, 5)
			}
			// The same list tells later whether a permission that is back by
			// then concerned a read. A snapshot goes on without a checkpoint.
			at, err := Probe(t.Context(), cfg)
			must(t, err)
			needs := known(log, at, func() func(string) bool { return cfg.Needs(at) })
			for path, need := range cases {
				if info, err := os.Lstat(in(path)); err != nil || info.IsDir() {
					continue
				}
				need = need && !(name == "snapshot" && strings.HasSuffix(path, ".head"))
				if needs(in(path)) != need {
					t.Errorf("%s: a read needs it: %v", path, !need)
				}
			}
			if !cfg.Needs(Revision{})(in("lock")) {
				t.Error("the lock does not count for an unknown installation")
			}

			// Damaged metadata ends a read before any query. It hides none of
			// these either.
			for _, file := range []string{"project.json", "head.json"} {
				whole, err := os.ReadFile(in(file))
				must(t, err)
				for _, path := range []string{"lock", "events", "graph.json"} {
					errs := known(log, at, func() map[string]error {
						write(t, in(file), "{")
						restore := deny(t, in(path))
						_, probed := Probe(t.Context(), cfg)
						_, bound := bind(t.Context(), cfg, log.run)
						errs := map[string]error{"read": read(), "bound": bound, "probed": probed}
						restore()
						write(t, in(file), string(whole))
						return errs
					})
					if file == "head.json" && errs["probed"] == nil {
						delete(errs, "probed") // which does not open it
					}
					for how, err := range errs {
						check(path, file+" is damaged, "+how, err, ErrInvalid)
					}
				}
			}

			// Every release needs the lock to tell that a change was cut short.
			write(t, in(selectionMarker), "{}")
			restore := deny(t, in("lock"))
			if err := read(); err != ErrAccess {
				t.Errorf("a denied lock beside an unfinished change gave %v", err)
			}
			restore()
			must(t, os.Remove(in(selectionMarker)))

			// Nobody opens a receipt without the option or without models.
			for _, option := range []bool{true, false} {
				if option {
					write(t, in("plan.json"), `{"plan_id":"PLAN-001","revision":2}`)
				} else {
					write(t, in("plan.json"), `{"plan_id":"PLAN-001","revision":2,"model_policy":{}}`)
				}
				log.cfg.CollectUsage = option
				r = log.reader()
				for _, file := range []string{"model-runs/" + hash + ".json", "model-runs/estimates/" + hash[:32] + ".json"} {
					restore := deny(t, in(file))
					if good {
						log.poll(r, 5)
					}
					log.respond = failing
					if err := read(); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrAccess) {
						t.Errorf("%s counts although it is not read: %v", file, err)
					}
					log.respond = respond
					restore()
				}
			}
			log.respond = failing

			// Every other directory of the metadata and the checkpoints of this
			// plan are listed to notice changes. Other checkpoints are not, and
			// the installation is not the project.
			scripts := filepath.Join(cfg.Runtime, "scripts")
			write(t, filepath.Join(scripts, "part/one.py"), "")
			for path, want := range map[string]error{in("archives/old"): ErrAccess, mine: ErrAccess, filepath.Dir(cfg.CheckpointDir): ErrAccess,
				filepath.Join(cfg.CheckpointDir, "other"): ErrInvalid, scripts: ErrRuntime, filepath.Join(scripts, "part"): ErrRuntime} {
				r = log.reader() // a changed installation needs another one
				restore := deny(t, path)
				for _, mode := range []os.FileMode{0, 0600} { // closed, or listed without a way in
					must(t, os.Chmod(path, mode))
					if err := read(); !errors.Is(err, want) || errors.Is(err, ErrAccess) != (want == ErrAccess) {
						t.Errorf("%s with mode %o gave %v", filepath.Base(path), mode, err)
					}
				}
				restore()
			}
		})
	}
}

// linked adds a worktree of the same repository that has the same plan.
func linked(t *testing.T, cfg Config) Config {
	t.Helper()
	cfg.Root = filepath.Join(filepath.Dir(cfg.Root), "linked")
	gitSetup(t, filepath.Join(filepath.Dir(cfg.Root), "work tree & data"), "worktree", "add", "-qb", "linked", cfg.Root)
	return cfg
}

// By the time that Git has failed, the permission can be back. Its words are
// the same as for a repository that is gone, so the reader must not take them
// for that, and never a missing commit for a branch without one.
func TestDeniedWhileGitRuns(t *testing.T) {
	for name, paths := range map[string][]string{
		"regular": {".git", ".git/HEAD", ".git/config", ".git/objects", ".git/refs", ".git/refs/heads", ".git/refs/heads/main"},
		"linked": {"../linked/.git", ".git", ".git/config", ".git/objects", ".git/refs", ".git/refs/heads/linked", ".git/worktrees", ".git/worktrees/linked",
			".git/worktrees/linked/HEAD", ".git/worktrees/linked/commondir"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := disposable(t)
			main := cfg.Root
			if name == "linked" {
				cfg = linked(t, cfg)
			}
			log := synthetic(t, cfg)
			var path string
			run := func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
				if cmd.Path == "/usr/bin/git" && path != "" {
					defer deny(t, path)()
				}
				return log.run(ctx, cmd)
			}
			r, err := bind(t.Context(), cfg, run)
			must(t, err)
			for _, file := range paths {
				path = filepath.Join(main, file)
				if _, err := bind(t.Context(), cfg, run); err != ErrAccess {
					t.Errorf("%s: bound with %v", file, err)
				}
				if view, err := r.Read(t.Context(), fixedClock); err != ErrAccess || view.WorktreeID != "" {
					t.Errorf("%s: read with %v", file, err)
				}
			}
			path = ""
			log.pollAs(r, separate...)

			// Damage looks the same to Git. Nobody can tell the commit then.
			for file, text := range map[string]string{"HEAD": "", "config": "[core\n", "refs/heads/" + map[string]string{"regular": "main", "linked": "linked"}[name]: ""} {
				file = filepath.Join(main, ".git", file)
				if name == "linked" && filepath.Base(file) == "HEAD" {
					file = filepath.Join(main, ".git/worktrees/linked/HEAD")
				}
				before, err := os.ReadFile(file)
				must(t, err)
				write(t, file, text)
				rejected(t, r, ErrAccess)
				write(t, file, string(before))
			}
			r, err = bind(t.Context(), cfg, run)
			must(t, err)
			log.pollAs(r, separate...)

			// A Git that hangs says no more than one that fails. A caller that
			// leaves says nothing about the checkout.
			if _, err := bind(t.Context(), cfg, func(context.Context, *exec.Cmd) ([]byte, error) { return nil, context.DeadlineExceeded }); err != ErrAccess {
				t.Errorf("a silent Git gave %v", err)
			}
			ctx, leave := context.WithCancel(t.Context())
			if _, err := bind(ctx, cfg, func(context.Context, *exec.Cmd) ([]byte, error) { leave(); return nil, context.Canceled }); err != context.Canceled {
				t.Errorf("a caller that left gave %v", err)
			}
		})
	}
	// A new repository has no commit and no file for its branch.
	cfg := disposable(t)
	must(t, os.RemoveAll(filepath.Join(cfg.Root, ".git")))
	gitSetup(t, cfg.Root, "init", "-q", "--template=", "--initial-branch=main")
	log := synthetic(t, cfg)
	if view := log.pollAs(log.reader(), separate...); view.Revision.Commit != "" {
		t.Errorf("invented the commit %s", view.Revision.Commit)
	}
}

// Git finds the repository through these files. If one of them was different
// for a moment, Core can have read another repository in the meantime.
func TestGitSettingsDuringQuery(t *testing.T) {
	for _, layout := range []string{"regular", "linked"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			cfg := disposable(t)
			common := filepath.Join(cfg.Root, ".git")
			record := common
			if layout == "linked" {
				cfg = linked(t, cfg)
				record = filepath.Join(common, "worktrees/linked")
			}
			log := synthetic(t, cfg)
			r := log.reader()
			cases := map[string]error{filepath.Join(common, "config"): ErrChanged, filepath.Join(record, "config.worktree"): ErrChanged, filepath.Join(record, "HEAD"): ErrChanged,
				filepath.Join(record, "index"): nil, filepath.Join(record, "logs/HEAD"): nil, filepath.Join(common, "description"): nil}
			if layout == "linked" {
				cases[filepath.Join(record, "gitdir")], cases[filepath.Join(record, "commondir")] = ErrChanged, ErrChanged
			}
			for file, want := range cases {
				text, err := os.ReadFile(file)
				if err != nil {
					write(t, file, "")
				}
				log.respond = func(name string) string {
					if name == separate[1] {
						write(t, file, "PRIVATE")
						write(t, file, string(text))
					}
					return replay(name)
				}
				if _, err := r.Read(t.Context(), fixedClock); err != want {
					t.Errorf("%s changed for a moment: %v", filepath.Base(file), err)
				}
			}
		})
	}
}

// known asks once this installation is known. The record of them is bounded and
// shared, so another test can push this one out of it at any moment.
func known[T any](log *trace, at Revision, ask func() T) (answer T) {
	for ok := false; !ok; _, ok = at.installed() {
		log.reader()
		answer = ask()
	}
	return answer
}

// Whoever compares permissions around a read asks here what to compare. An
// unused part must not take a reading away.
func TestDependsOnRepository(t *testing.T) {
	object := func(root string) string {
		all, err := filepath.Glob(filepath.Join(root, ".git/objects/??/*"))
		must(t, err)
		return all[0]
	}
	for name, release := range map[string]func(*testing.T, Config) *trace{"5.3.0": synthetic, "5.4.0": synthetic54, "snapshot": synthetic53s} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			main := disposable(t)
			side := linked(t, main)
			gitSetup(t, main.Root, "checkout", "-qb", "topic/one")
			for _, cfg := range []Config{main, side} {
				log := release(t, cfg)
				first, err := Probe(t.Context(), cfg)
				must(t, err)
				log.reader()
				at, err := Probe(t.Context(), cfg)
				must(t, err)
				if at != first {
					t.Fatal("learning about the installation changed the revision")
				}
				common, blob := filepath.Join(main.Root, ".git"), object(main.Root)
				record, branch := common, []string{"refs/heads/topic", "refs/heads/topic/one"}
				if cfg == side {
					record, branch = filepath.Join(common, "worktrees/linked"), []string{"refs/heads/linked"}
				}
				want := map[string]bool{main.Root: true, filepath.Dir(main.Root): true, filepath.Join(cfg.Root, ".git"): true, record: true, filepath.Join(record, "HEAD"): true, common: true,
					filepath.Join(common, "config"): true, filepath.Join(common, "objects"): true, filepath.Join(common, "refs"): true, filepath.Join(common, "refs/heads"): true,
					filepath.Join(common, "HEAD"): cfg != side, filepath.Join(common, "worktrees"): cfg == side, filepath.Join(record, "gitdir"): true, filepath.Join(record, "commondir"): true,
					filepath.Join(common, "index"): false, filepath.Join(common, "logs"): false, filepath.Join(record, "index"): false,
					filepath.Dir(blob): name == "snapshot", filepath.Join(common, "objects/pack"): name == "snapshot"}
				for _, ref := range []string{"refs/heads/topic", "refs/heads/topic/one", "refs/heads/linked", "refs/heads/main"} {
					want[filepath.Join(common, ref)] = slices.Contains(branch, ref)
				}
				depends := known(log, at, func() []string { return at.Depends(cfg.Root) })
				for path, need := range want {
					if slices.Contains(depends, path) != need {
						t.Errorf("%s of %s: a read depends on it: %v", path, filepath.Base(cfg.Root), !need)
					}
				}
				if slices.Contains(known(log, at, at.Objects), blob) != (name == "snapshot") {
					t.Error("wrong decision about single objects")
				}
				if cfg.Runtime = ""; true {
					cfg.Python = ""
					idle, err := Probe(t.Context(), cfg)
					must(t, err)
					if idle.Objects() != nil || slices.Contains(idle.Depends(cfg.Root), filepath.Dir(blob)) {
						t.Error("nobody reads objects without an installation")
					}
				}
			}
		})
	}
	if (Revision{}).Depends("/") != nil {
		t.Error("depends on a repository without one")
	}
}
