package pyramid

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// Revision holds local invalidation keys only. Workspace is the one private
// checkpoint directory belonging to this plan. Never publish these fields.
type Revision struct {
	Git, Runtime [32]byte
	Workspace    string
}

// Probe checks an authorized Git HEAD, the optional installation and the
// checkpoint location without starting Python. The caller separately tracks
// the working tree, metadata, events and the contents of Workspace.
func Probe(ctx context.Context, cfg Config) (Revision, error) {
	var v Revision
	if !canonical(cfg.Root) {
		return v, ErrScope
	}
	r := &Reader{config: cfg, run: execute}
	var p publication
	if _, err := os.Lstat(filepath.Join(cfg.Root, ".git")); !os.IsNotExist(err) {
		if err := r.git(ctx, &p); err != nil {
			return v, err
		}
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
		v.Runtime = sha256.Sum256([]byte(fmt.Sprintf("%x %v", p.scripts, p.interpreter)))
	}
	if cfg.CheckpointDir != "" {
		dir := filepath.Join(cfg.Root, ".pyramid")
		if !external(cfg.Root, cfg.CheckpointDir) || !canonical(dir) {
			return v, ErrScope
		}
		if err := p.readProject(dir); err != nil {
			return v, err
		}
		var err error
		v.Workspace, err = r.workspace(p.plan, p.created)
		if err != nil {
			return v, err
		}
	}
	return v, ctx.Err()
}
