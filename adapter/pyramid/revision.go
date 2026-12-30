package pyramid

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Revision holds local invalidation keys only. Workspace is the one private
// checkpoint directory belonging to this plan. Never publish these fields.
type Revision struct {
	Git, Runtime [32]byte
	Workspace    string

	repository
	build
}

// installed tells what the runtime of this revision can do. Nobody knows that
// before the first Bind.
func (v Revision) installed() (can abilities, known bool) {
	probed.Lock()
	defer probed.Unlock()
	can, known = probed.builds[v.build]
	return can, known
}

// locks tells whether a query opens the project's lock. Until the installation
// is known it may.
func (v Revision) locks() bool {
	can, known := v.installed()
	return !known || can.repairs || can.snapshot
}

// measures tells whether Core may compare the sources with an earlier commit.
// Only a snapshot does, for the coverage of changed lines.
func (v Revision) measures() bool {
	can, known := v.installed()
	return v.release != "" && (can.snapshot || !known)
}

// Repository is the directory that all worktrees of this checkout share.
func (v Revision) Repository() string { return v.shared }

// Depends lists what Git needs for a read of this checkout, with the way to its
// repository but without the objects in files of their own. That was measured
// by denying each path of a repository to every supported release. The index,
// logs, hooks and the HEAD that a linked worktree shares have no effect. It
// does not follow alternates or an included config.
func (v Revision) Depends(root string) []string {
	if v.shared == "" {
		return nil
	}
	all := []string{filepath.Join(root, ".git"), v.record, filepath.Dir(v.record)}
	for path := v.shared; path != filepath.Dir(path); path = filepath.Dir(path) {
		all = append(all, path) // that of a linked worktree can be anywhere
	}
	for _, name := range []string{"HEAD", "gitdir", "commondir", "config.worktree"} {
		all = append(all, filepath.Join(v.record, name))
	}
	for _, name := range []string{"config", "packed-refs", "refs", "reftable", "objects"} {
		all = append(all, filepath.Join(v.shared, name))
	}
	for path := v.branch; strings.HasPrefix(path, filepath.Join(v.shared, "refs")+"/"); path = filepath.Dir(path) {
		all = append(all, path)
	}
	all = append(all, inside(filepath.Join(v.shared, "reftable"))...)
	if v.measures() {
		all = append(all, inside(filepath.Join(v.shared, "objects"))...)
		all = append(all, inside(filepath.Join(v.shared, "objects/pack"))...)
	}
	return all
}

// Objects lists the objects in files of their own if a read can need them.
// There can be thousands, so it stops at the limit of an inventory.
func (v Revision) Objects() []string {
	if !v.measures() {
		return nil
	}
	var all []string
	for _, dir := range inside(filepath.Join(v.shared, "objects")) {
		if len(filepath.Base(dir)) == 2 && len(all) < maxEntries {
			all = append(all, inside(dir)...)
		}
	}
	return all
}

func inside(dir string) []string {
	f, _, err := open(dir, true)
	if err != nil {
		return nil // missing, or denied and then noticed at the directory
	}
	defer f.Close()
	names, _ := f.Readdirnames(maxEntries)
	for i, name := range names {
		names[i] = filepath.Join(dir, name)
	}
	return names
}

// Needs returns a function that tells whether a read opens this file of the
// metadata directory or of Workspace. The answer for the lock and checkpoints
// depends on what the installation of this revision can do. Until that is
// known they count.
func (cfg Config) Needs(v Revision) func(file string) bool {
	can, _ := v.installed()
	all := cfg.places(v.locks())
	return func(file string) bool {
		return slices.ContainsFunc(all, func(at place) bool {
			if at.fits == nil {
				return file == at.path || strings.HasPrefix(file, at.path+"/")
			}
			// A snapshot leaves the continuation out if it cannot read one.
			return filepath.Dir(file) == at.path && at.fits.MatchString(filepath.Base(file)) && !(at.fits == headName && can.snapshot)
		})
	}
}

// Probe checks an authorized Git HEAD, the optional installation and the
// checkpoint location without starting Python. The caller separately tracks
// the working tree, metadata, events and the contents of Workspace. A failed
// probe still names Workspace if the plan's own record could be read, so that
// the caller never keeps the reading of an earlier plan.
func Probe(ctx context.Context, cfg Config) (Revision, error) {
	v, err := probe(ctx, cfg)
	return v, cfg.reason(err, v.locks())
}

func probe(ctx context.Context, cfg Config) (Revision, error) {
	var v Revision
	if err := located(cfg.Root); err != nil {
		return v, err
	}
	r := &Reader{config: cfg, run: execute}
	var p publication
	var plan error
	dir := filepath.Join(cfg.Root, ".pyramid")
	if cfg.CheckpointDir != "" {
		if !external(cfg.Root, cfg.CheckpointDir) {
			return v, ErrScope
		}
		if err := located(dir); err != nil {
			return v, err
		}
		if plan = p.readProject(dir); plan == nil {
			v.Workspace, plan = r.workspace(p.plan, p.created)
		}
	}
	if _, err := os.Lstat(filepath.Join(cfg.Root, ".git")); !os.IsNotExist(err) {
		if err := r.git(ctx, &p); err != nil {
			return v, err
		}
		v.repository = p.repository
		v.Git = sha256.Sum256([]byte(fmt.Sprintf("%q %s %v", p.head, p.commit, p.headVersion)))
	}
	if cfg.Runtime != "" || cfg.Python != "" {
		resolved, err := filepath.EvalSymlinks(cfg.Python)
		if err != nil || !external(cfg.Root, cfg.Runtime) || !external(cfg.Root, cfg.Python) || !external(cfg.Root, resolved) {
			return v, ErrRuntime
		}
		r.config.Python = resolved
		if err := r.installation(ctx, &p); err != nil {
			return v, err
		}
		v.build = p.build
		v.Runtime = sha256.Sum256([]byte(fmt.Sprintf("%s %x %v", p.release, p.scripts, p.interpreter)))
	}
	if cfg.CheckpointDir != "" {
		// A storage switch can move the plan away for a while. Report the
		// interruption then, not a missing plan.
		if err := interrupted(ctx, dir); err != nil {
			return v, err
		}
		if plan != nil {
			return v, plan
		}
	}
	return v, ctx.Err()
}
