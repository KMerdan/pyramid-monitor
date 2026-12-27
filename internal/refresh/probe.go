package refresh

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"golang.org/x/sys/unix"
)

// Inputs are trusted local settings, never client paths. CheckpointDir is
// Core's base. MeterDir must already be narrowed to one authorized ledger.
type Inputs struct {
	// ProbeHistory returns the projection stamp for this binding only.
	ProbeHistory                             func(context.Context) ([32]byte, error)
	Runtime, Python, CheckpointDir, MeterDir string
}

func (in Inputs) valid(root string) bool {
	for _, path := range []string{in.Runtime, in.Python, in.CheckpointDir, in.MeterDir} {
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return false
		}
		a, _ := filepath.Rel(root, path)
		b, _ := filepath.Rel(path, root)
		if filepath.IsLocal(a) || filepath.IsLocal(b) {
			return false
		}
	}
	return (in.Runtime == "") == (in.Python == "")
}

type Changes struct {
	Source, Publication, Events, Checkpoint, Git, Runtime, Meter, History bool
}

func (c Changes) Pyramid() bool {
	return c.Source || c.Publication || c.Events || c.Checkpoint || c.Git || c.Runtime
}

type revision struct {
	pyramid.Revision
	source, publication, events, checkpoint, meter, history [32]byte
}

func (r revision) changes(old revision, first bool, in Inputs) Changes {
	return Changes{
		Source:      first || r.source != old.source,
		Publication: first || r.publication != old.publication,
		Events:      first || r.events != old.events,
		Checkpoint:  in.CheckpointDir != "" && (first || r.Workspace != old.Workspace || r.checkpoint != old.checkpoint),
		Git:         first || r.Git != old.Git,
		Runtime:     in.Runtime != "" && (first || r.Runtime != old.Runtime),
		History:     in.ProbeHistory != nil && (first || r.history != old.history),
		Meter:       in.MeterDir != "" && (first || r.meter != old.meter),
	}
}

func (h *Binding[T]) probe(ctx context.Context) (revision, []target, error) {
	var v revision
	if err := h.reg.Check(ctx); err != nil {
		return v, nil, err
	}
	root, in := h.reg.Root(), h.inputs
	cfg := pyramid.Config{Root: root, WorktreeID: h.reg.ID(), Runtime: in.Runtime,
		Python: in.Python, CheckpointDir: in.CheckpointDir}
	native, err := pyramid.Probe(ctx, cfg)
	if err != nil {
		return v, nil, err
	}
	v.Revision = native
	meta := filepath.Join(root, ".pyramid")
	f := inventory{ctx: ctx, budget: maxTargets}
	var git unix.Stat_t
	if path := filepath.Join(root, ".git"); unix.Lstat(path, &git) == nil {
		f.add(path, &git)
	}
	// Reserve space for all independent sources before the wider tree.
	for _, tree := range []struct {
		path           string
		stamp          *[32]byte
		limit, watches int
		skip           []string
	}{
		{meta, &v.publication, 20000, 5, []string{"events"}},
		{filepath.Join(meta, "events"), &v.events, 20000, 1, nil},
		{v.Workspace, &v.checkpoint, 20000, 5, nil},
		{in.MeterDir, &v.meter, 16384, 1, nil},
		{root, &v.source, 100000, maxTargets, []string{".git", ".pyramid"}},
	} {
		if tree.path == "" {
			continue
		}
		f.budget = min(maxTargets, len(f.targets)+tree.watches)
		err := f.scan(tree.path, tree.stamp, tree.limit, tree.skip)
		if err != nil {
			return v, nil, err
		}
	}
	if in.ProbeHistory != nil {
		v.history, err = in.ProbeHistory(ctx)
		if err != nil {
			return v, nil, err
		}
	}
	return v, f.targets, ctx.Err()
}

type inventory struct {
	ctx     context.Context
	targets []target
	budget  int
}

func (f *inventory) add(path string, st *unix.Stat_t) {
	if len(f.targets) < f.budget && (st.Mode&unix.S_IFMT == unix.S_IFDIR || st.Mode&unix.S_IFMT == unix.S_IFREG) {
		f.targets = append(f.targets, target{path, uint64(st.Dev), uint64(st.Ino)})
	}
}

// Fingerprint names and stat metadata, including ctime so an in-place edit
// with a restored mtime still invalidates. Never open the source files or
// follow a symlink while walking the tree.
func (f *inventory) scan(path string, stamp *[32]byte, remaining int, skip []string) error {
	var root unix.Stat_t
	if err := unix.Lstat(path, &root); os.IsNotExist(err) {
		return nil // missing is a distinct stamp, including before first use
	} else if err != nil || root.Mode&unix.S_IFMT != unix.S_IFDIR {
		return store.ErrScope
	}
	if canonical, err := filepath.EvalSymlinks(path); err != nil || path != canonical {
		return store.ErrScope
	}
	h := sha256.New()
	var walk func(int, string, string, *unix.Stat_t, int) error
	walk = func(parent int, name, path string, st *unix.Stat_t, depth int) error {
		if err := f.ctx.Err(); err != nil {
			return err
		}
		if depth > 64 {
			return pyramid.ErrLimit
		}
		fmt.Fprintf(h, "%d %q %d %d %d %d %d %d\n", depth, name, st.Dev, st.Ino, st.Mode, st.Size, st.Ctim.Sec, st.Ctim.Nsec)
		f.add(path, st)
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return nil
		}
		fd, err := unix.Openat(parent, name, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		dir := os.NewFile(uintptr(fd), path)
		defer dir.Close()
		names, err := dir.Readdirnames(remaining + 1)
		if err != nil && err != io.EOF {
			return err
		}
		remaining -= len(names)
		if remaining < 0 {
			return pyramid.ErrLimit
		}
		slices.Sort(names)
		for _, child := range names {
			if depth == 0 && slices.Contains(skip, child) {
				continue
			}
			var next unix.Stat_t
			if err := unix.Fstatat(fd, child, &next, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return err
			}
			if err := walk(fd, child, filepath.Join(path, child), &next, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(unix.AT_FDCWD, path, path, &root, 0); err != nil {
		return err
	}
	h.Sum(stamp[:0])
	return nil
}
