package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Project names one explicitly authorized root. Metadata names an optional
// adapter-owned child directory to pin as part of the project instance.
// Outside Git both Plain and Metadata must be supplied.
type Project struct {
	Root     string
	Metadata string
	Plain    bool
}

type identity struct {
	anchor string // checkout directory, independent of its name
	stamp  string // checkout, repository, worktree admin and project instances
}

func canonicalDir(path string) (string, error) {
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\r\n") {
		return "", ErrScope
	}
	info, err := os.Lstat(filepath.Clean(path))
	if err != nil || !info.IsDir() {
		return "", ErrScope
	}
	return filepath.EvalSymlinks(path)
}

// Never create state while probing an untrusted destination. Reject Git
// checkouts even when they have never been registered with this monitor.
func outsideGit(path string) bool {
	for {
		if _, err := os.Lstat(filepath.Join(path, ".git")); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return true
		}
		path = parent
	}
}

func contains(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func directoryID(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return "", ErrScope
	}
	stat := info.Sys().(*syscall.Stat_t)
	generation := birth(path, stat)
	if generation == "" || generation == "0.0" {
		// Device and inode alone can be recycled by an immediate restore.
		return "", ErrScope
	}
	return fmt.Sprintf("%d.%d.%s", stat.Dev, stat.Ino, generation), nil
}

func identify(ctx context.Context, p Project, stateDir string) (identity, error) {
	root, err := canonicalDir(p.Root)
	if err != nil || root != p.Root || contains(root, stateDir) || contains(stateDir, root) {
		return identity{}, ErrScope
	}
	anchor, err := directoryID(root)
	if err != nil {
		return identity{}, err
	}
	id := identity{anchor: anchor, stamp: anchor}
	if p.Metadata != "" {
		if !filepath.IsLocal(p.Metadata) || filepath.Base(p.Metadata) != p.Metadata || p.Metadata == "." {
			return identity{}, ErrScope
		}
		meta, err := directoryID(filepath.Join(root, p.Metadata))
		if err != nil {
			return identity{}, err
		}
		id.stamp += "/" + meta
	}
	if p.Plain {
		if p.Metadata == "" || !outsideGit(root) {
			return identity{}, ErrScope
		}
		return id, nil
	}

	// Git owns repository discovery. Check the exact top level and reject a
	// linked checkout whose administrative record points at a different root.
	marker := filepath.Join(root, ".git")
	info, err := os.Lstat(marker)
	if err != nil || !(info.IsDir() || info.Mode().IsRegular()) {
		return identity{}, ErrScope
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/git", "rev-parse", "--show-toplevel", "--absolute-git-dir", "--path-format=absolute", "--git-common-dir")
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0"}
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return identity{}, ctx.Err()
	}
	parts := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if err != nil || len(parts) != 3 || parts[0] != root {
		return identity{}, ErrScope
	}
	admin, common := parts[1], parts[2]
	if info.IsDir() {
		if admin != marker || common != marker {
			return identity{}, ErrScope
		}
	} else if filepath.Dir(admin) != filepath.Join(common, "worktrees") || !pointsBack(admin, marker) {
		return identity{}, ErrScope
	}
	for _, dir := range []string{common, admin} {
		canonical, err := canonicalDir(dir)
		if err != nil || canonical != dir || contains(dir, stateDir) {
			return identity{}, ErrScope
		}
		key, err := directoryID(dir)
		if err != nil {
			return identity{}, err
		}
		id.stamp += "/" + key
	}
	return id, nil
}

func pointsBack(admin, marker string) bool {
	back := filepath.Join(admin, "gitdir")
	info, err := os.Lstat(back)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(back)
	if err != nil {
		return false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(b) > 8192 {
		return false
	}
	path := strings.TrimSuffix(string(b), "\n")
	if !filepath.IsAbs(path) {
		path = filepath.Join(admin, path)
	}
	return filepath.Clean(path) == marker
}
