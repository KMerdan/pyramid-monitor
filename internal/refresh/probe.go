package refresh

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/KMerdan/pyramid-monitor/adapter/pyramid"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"golang.org/x/sys/unix"
)

// Inputs are trusted local settings, never client paths. CheckpointDir is
// Core's base. MeterDir must already be narrowed to one authorized ledger.
// ActivityDir holds Core's record of model requests for all projects. Receipts
// tells that the reader takes the project's own model receipts as well.
type Inputs struct {
	Receipts  bool
	UsageOnly bool // a meter or history without a native project reader
	// ProbeHistory returns the projection stamp for this binding only.
	ProbeHistory                                          func(context.Context) ([32]byte, error)
	Runtime, Python, CheckpointDir, MeterDir, ActivityDir string
}

func (in Inputs) valid(root string) bool {
	for _, path := range []string{in.Runtime, in.Python, in.CheckpointDir, in.MeterDir, in.ActivityDir} {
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
	Source, Publication, Events, Checkpoint, Git, Runtime, Activity, Meter, History bool
}

func (c Changes) Pyramid() bool {
	return c.Source || c.Publication || c.Events || c.Checkpoint || c.Git || c.Runtime || c.Activity
}

type revision struct {
	pyramid.Revision
	source, publication, events, checkpoint, activity, meter, history [32]byte
}

func (r revision) changes(old revision, first bool, in Inputs) Changes {
	return Changes{
		Source:      first || r.source != old.source,
		Publication: first || r.publication != old.publication,
		Events:      first || r.events != old.events,
		Checkpoint:  in.CheckpointDir != "" && (first || r.Workspace != old.Workspace || r.checkpoint != old.checkpoint),
		Git:         first || r.Git != old.Git,
		Runtime:     in.Runtime != "" && (first || r.Runtime != old.Runtime),
		Activity:    in.ActivityDir != "" && (first || r.activity != old.activity),
		History:     in.ProbeHistory != nil && (first || r.history != old.history),
		Meter:       in.MeterDir != "" && (first || r.meter != old.meter),
	}
}

// sight is what a probe saw besides the revision. Places are everything else
// that a read depends on, mostly in the Git repository. Normal work changes
// them all the time, so they are no part of the revision. Trees are the entries
// of the metadata and the checkpoints and directories leading to candidates.
type sight struct {
	targets       []target
	places, trees notes
	activity      notes // which is not a part of the project
}

func (h *Binding[T]) config() pyramid.Config {
	in := h.inputs
	return pyramid.Config{Root: h.reg.Root(), WorktreeID: h.reg.ID(), Runtime: in.Runtime,
		Python: in.Python, CheckpointDir: in.CheckpointDir, CollectUsage: in.Receipts}
}

// lost tells that a permission which a read between these two probes needed was
// taken away and is back. Nothing says what the read made of that.
func (h *Binding[T]) lost(v revision, before, after sight) bool {
	needs := sync.OnceValue(func() func(string) bool { return h.config().Needs(v.Revision) }) // reads the plan
	return before.places.touched(after.places, nil) || before.trees.touched(after.trees, func(path string, n note) bool {
		return n.dir || needs()(path)
	})
}

func (h *Binding[T]) probe(ctx context.Context) (revision, sight, error) {
	var v revision
	var saw sight
	if err := h.reg.Readable(ctx); err != nil {
		return v, saw, err
	}
	root, in := h.reg.Root(), h.inputs
	var err error
	v.Revision, err = pyramid.Probe(ctx, h.config())
	if err != nil {
		return v, saw, err // names the plan if it could
	}
	saw = sight{places: notes{}, trees: notes{}, activity: notes{}}
	saw.places.way(root)
	saw.places.look(v.Depends(root)...)
	if in.CheckpointDir != "" {
		saw.places.way(in.CheckpointDir)
	}
	if in.ActivityDir != "" {
		saw.activity.way(in.ActivityDir)
	}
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
		noted          bool
	}{
		{meta, &v.publication, 20000, 5, []string{"events"}, true},
		{filepath.Join(meta, "events"), &v.events, 20000, 1, nil, true},
		{v.Workspace, &v.checkpoint, 20000, 5, nil, true},
		{in.MeterDir, &v.meter, 16384, 1, nil, false},
	} {
		if tree.path == "" || in.UsageOnly && tree.stamp != &v.meter {
			continue
		}
		f.budget = min(maxTargets, len(f.targets)+tree.watches)
		publication := tree.stamp == &v.publication
		f.note = func(path string, st *unix.Stat_t) {
			if publication && pyramid.ResourceParent(meta, path) && st.Mode&unix.S_IFMT == unix.S_IFDIR {
				// Retain the permission-loss check without treating a registry
				// rename in this directory as a change to the current plan.
				saw.places.add(path, st)
			} else if tree.noted {
				saw.trees.add(path, st)
			}
		}
		err := f.scan(tree.path, tree.stamp, tree.limit, tree.skip, publication)
		if errors.Is(err, os.ErrPermission) && tree.path != in.MeterDir {
			err = store.ErrAccess // to the project or this plan's checkpoints
		}
		if err != nil {
			return v, saw, err
		}
	}
	if !in.UsageOnly {
		f.budget = maxTargets
		f.note = func(path string, st *unix.Stat_t) {
			if st.Mode&unix.S_IFMT == unix.S_IFDIR {
				saw.trees.add(path, st)
			}
		}
		if v.Repository() != "" {
			var paths []string
			paths, err = h.config().SourcePaths(ctx)
			if err == nil {
				err = f.candidates(root, paths, &v.source)
			}
		} else {
			err = f.scan(root, &v.source, 100000, []string{".git", ".pyramid"}, false)
		}
		if errors.Is(err, os.ErrPermission) {
			err = store.ErrAccess
		}
		if err != nil {
			return v, saw, err
		}
	}
	saw.targets = f.targets
	if in.ActivityDir != "" {
		v.activity = activity(in.ActivityDir)
	}
	if in.ProbeHistory != nil {
		v.history, err = in.ProbeHistory(ctx)
		if err != nil {
			return v, saw, err
		}
	}
	return v, saw, ctx.Err()
}

// activity stamps the one store that Core reads there. The usage database next
// to it changes with every command. An unreadable store is a state as well.
func activity(dir string) (sum [32]byte) {
	h := sha256.New()
	for _, name := range []string{"model-activity.sqlite3", "model-activity.sqlite3-wal", "model-activity.sqlite3-journal"} {
		var st unix.Stat_t
		err := unix.Lstat(filepath.Join(dir, name), &st)
		fmt.Fprintf(h, "%v %d %d %d %d %d %d\n", err, st.Dev, st.Ino, st.Mode, st.Size, st.Ctim.Sec, st.Ctim.Nsec)
	}
	h.Sum(sum[:0])
	return sum
}

type inventory struct {
	ctx     context.Context
	targets []target
	budget  int
	note    func(string, *unix.Stat_t)
}

func (f *inventory) add(path string, st *unix.Stat_t) {
	if len(f.targets) < f.budget && (st.Mode&unix.S_IFMT == unix.S_IFDIR || st.Mode&unix.S_IFMT == unix.S_IFREG) {
		t := target{path, uint64(st.Dev), uint64(st.Ino)}
		if !slices.Contains(f.targets, t) {
			f.targets = append(f.targets, t)
		}
	}
}

// Dirty paths can stay dirty across edits. Compare their change times as
// well, and check parents relative to the grant without following links.
func (f *inventory) candidates(root string, paths []string, stamp *[32]byte) error {
	h := sha256.New()
	fd, err := unix.Open(root, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return err
	}
	f.add(root, &st)
	f.note(root, &st)
	for _, name := range paths {
		if err := f.ctx.Err(); err != nil {
			return err
		}
		if err := f.candidate(fd, root, name, 0, &st); err != nil {
			if !os.IsNotExist(err) && !errors.Is(err, unix.ENOTDIR) && !errors.Is(err, unix.ELOOP) {
				return err
			}
			st = unix.Stat_t{}
		}
		fmt.Fprintf(h, "%q %d %d %d %d %d %d\n", name, st.Dev, st.Ino, st.Mode, st.Size, st.Ctim.Sec, st.Ctim.Nsec)
	}
	h.Sum(stamp[:0])
	return nil
}

func (f *inventory) candidate(parent int, dir, rel string, depth int, st *unix.Stat_t) error {
	if depth >= 64 {
		return pyramid.ErrLimit
	}
	name, rest, more := strings.Cut(rel, "/")
	path := filepath.Join(dir, name)
	if err := unix.Fstatat(parent, name, st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	f.add(path, st)
	f.note(path, st)
	if !more || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return nil
	}
	fd, err := unix.Openat(parent, name, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return f.candidate(fd, path, rest, depth+1, st)
}

// Fingerprint names and stat metadata, including ctime so an in-place edit
// with a restored mtime still invalidates. Never open the source files or
// follow a symlink while walking the tree.
func (f *inventory) scan(path string, stamp *[32]byte, remaining int, skip []string, publication bool) error {
	var root unix.Stat_t
	if err := unix.Lstat(path, &root); os.IsNotExist(err) {
		return nil // missing is a distinct stamp, including before first use
	} else if errors.Is(err, os.ErrPermission) {
		return err
	} else if err != nil || root.Mode&unix.S_IFMT != unix.S_IFDIR {
		return store.ErrScope
	}
	if canonical, err := filepath.EvalSymlinks(path); errors.Is(err, os.ErrPermission) {
		return err
	} else if err != nil || path != canonical {
		return store.ErrScope
	}
	meta := path
	h := sha256.New()
	var walk func(int, string, string, *unix.Stat_t, int) error
	walk = func(parent int, name, path string, st *unix.Stat_t, depth int) error {
		if err := f.ctx.Err(); err != nil {
			return err
		}
		if depth > 64 {
			return pyramid.ErrLimit
		}
		if publication && st.Mode&unix.S_IFMT == unix.S_IFDIR && pyramid.ResourceParent(meta, path) {
			fmt.Fprintf(h, "%d %q %d %d %d\n", depth, name, st.Dev, st.Ino, st.Mode)
		} else {
			fmt.Fprintf(h, "%d %q %d %d %d %d %d %d\n", depth, name, st.Dev, st.Ino, st.Mode, st.Size, st.Ctim.Sec, st.Ctim.Nsec)
		}
		f.add(path, st)
		f.note(path, st)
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
			full := filepath.Join(path, child)
			resource := publication && depth < 2 && pyramid.ResourceRecord(meta, full)
			if err := unix.Fstatat(fd, child, &next, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				if resource && os.IsNotExist(err) {
					continue
				}
				return err
			}
			if resource && next.Mode&unix.S_IFMT == unix.S_IFREG && next.Nlink == 1 {
				continue
			}
			if err := walk(fd, child, full, &next, depth+1); err != nil {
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
