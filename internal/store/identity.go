package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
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
	if err != nil {
		return "", refusal(err)
	}
	if !info.IsDir() {
		return "", ErrScope
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", refusal(err)
	}
	return resolved, nil
}

// gone tells that a path leads nowhere or to something else.
func gone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) || errors.Is(err, ErrScope)
}

// A permission problem says nothing about what is behind it, and neither does
// a lack of descriptors or a disk error. Only a path that is gone means that
// the registered checkout is no longer there. Pass the error of the call that
// failed. Another look can come after the permission returned.
func refusal(err error) error {
	switch {
	case errors.Is(err, os.ErrPermission):
		return ErrAccess
	case err == nil || gone(err):
		return ErrScope
	}
	return ErrUnsure
}

// Never create state while probing an untrusted destination. Reject Git
// checkouts even when they have never been registered with this monitor.
func outsideGit(path string) error {
	for {
		if _, err := os.Lstat(filepath.Join(path, ".git")); !errors.Is(err, os.ErrNotExist) {
			return refusal(err)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return nil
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
	if err != nil {
		return "", refusal(err)
	}
	if !info.IsDir() {
		return "", ErrScope
	}
	stat := info.Sys().(*syscall.Stat_t)
	generation, err := birth(path, stat)
	if err != nil {
		return "", refusal(err)
	}
	if generation == "" || generation == "0.0" {
		// Device and inode alone can be recycled by an immediate restore.
		return "", ErrScope
	}
	return fmt.Sprintf("%d.%d.%s", stat.Dev, stat.Ino, generation), nil
}

// gitPath is a variable for tests that take a permission away while Git runs.
var gitPath = "/usr/bin/git"

// discover asks Git for the checkout, its worktree record and its repository.
// Git never looks above root, where another repository could answer instead. It
// has two seconds, even if the caller has more.
func discover(ctx context.Context, root string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, gitPath, "rev-parse", "--show-toplevel", "--absolute-git-dir", "--path-format=absolute", "--git-common-dir")
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(root)}
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return strings.Split(strings.TrimSuffix(string(output), "\n"), "\n"), err
}

// identify returns with an error whatever part it could verify until then.
// ErrScope means that a part of the project is missing or leads elsewhere.
// These paths themselves have to show that. Git only confirms them. It fails
// in the same way for a repository that is gone, damaged or out of reach, and
// by the time that somebody looks why, the permission can be back. If it does
// not answer at all, it does not confirm them either.
func identify(ctx context.Context, p Project, stateDir string) (identity, error) {
	root, err := canonicalDir(p.Root)
	if err != nil {
		return identity{}, err
	}
	if root != p.Root || contains(root, stateDir) || contains(stateDir, root) {
		return identity{}, ErrScope
	}
	anchor, err := directoryID(root)
	if err != nil {
		return identity{}, err
	}
	id := identity{anchor: anchor, stamp: anchor}
	verify := func(dir string) error {
		if contains(dir, stateDir) {
			return ErrScope
		}
		key, err := directoryID(dir)
		if err == nil {
			id.stamp += "/" + key
		}
		return err
	}
	if p.Metadata != "" {
		if !filepath.IsLocal(p.Metadata) || filepath.Base(p.Metadata) != p.Metadata || p.Metadata == "." {
			return id, ErrScope
		}
		if err := verify(filepath.Join(root, p.Metadata)); err != nil {
			return id, err
		}
	}
	if p.Plain {
		if p.Metadata == "" {
			return id, ErrScope
		}
		return id, outsideGit(root)
	}

	marker := filepath.Join(root, ".git")
	info, err := os.Lstat(marker)
	if err != nil {
		return id, refusal(err)
	}
	if !(info.IsDir() || info.Mode().IsRegular()) {
		return id, ErrScope
	}
	said, unsaid := discover(ctx, root)
	if err := ctx.Err(); err != nil {
		return id, err // the caller has left
	}
	common, admin := marker, marker
	if !info.IsDir() {
		if common, admin, err = linked(marker); err != nil {
			if common != "" {
				_ = verify(common) // enough to tell another repository
			}
			return id, refusal(err)
		}
	}
	for _, dir := range []string{common, admin} {
		if err := verify(dir); err != nil {
			return id, err
		}
	}
	if !info.IsDir() {
		// Reject a checkout whose record points at a different root.
		back, err := pointer(filepath.Join(admin, "gitdir"), "")
		if err != nil {
			return id, refusal(err)
		}
		if back != marker {
			return id, ErrScope
		}
	}
	if unsaid == nil && slices.Equal(said, []string{root, admin, common}) {
		return id, nil
	}
	if errors.Is(unsaid, os.ErrPermission) {
		return id, ErrAccess
	}
	return id, obstacle(admin, common)
}

// pointer resolves the path held by a Git link file. Git empties such a file
// before it writes another path, so an empty one says nothing.
func pointer(file, prefix string) (string, error) {
	info, err := os.Lstat(file)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", ErrScope
	}
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil {
		return "", err
	}
	path, ok := strings.CutPrefix(strings.TrimSuffix(string(b), "\n"), prefix)
	if !ok || path == "" || len(b) > 8192 {
		return "", ErrUnsure
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(file), path)
	}
	return filepath.Clean(path), nil
}

// linked follows the .git file of a linked worktree, the only supported kind,
// to its repository and its record there. If just the repository keeps it from
// getting there, it returns that one with the error.
func linked(marker string) (common, admin string, err error) {
	path, err := pointer(marker, "gitdir: ")
	if err != nil {
		return "", "", err
	}
	admin, err = filepath.EvalSymlinks(path)
	if err == nil && filepath.Base(filepath.Dir(admin)) != "worktrees" {
		return "", "", ErrScope
	}
	if err == nil {
		return filepath.Dir(filepath.Dir(admin)), admin, nil
	}
	records := filepath.Dir(path)
	if _, hidden := os.Lstat(records); errors.Is(hidden, os.ErrPermission) && filepath.Base(records) == "worktrees" {
		common, _ = filepath.EvalSymlinks(filepath.Dir(records))
	}
	return common, "", err
}

// obstacle explains why Git did not confirm a checkout whose own directories
// are the right ones. The answer is only good for a message, except that a
// worktree record can name another repository.
func obstacle(admin, common string) error {
	if admin != common {
		other, err := pointer(filepath.Join(admin, "commondir"), "")
		if err == nil {
			other, err = filepath.EvalSymlinks(other)
		}
		if err == nil && other != common {
			return ErrScope
		}
		if errors.Is(err, os.ErrPermission) {
			return ErrAccess
		}
	}
	for _, path := range []string{filepath.Join(admin, "HEAD"), filepath.Join(common, "config")} {
		f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
		if err == nil {
			f.Close()
		} else if errors.Is(err, os.ErrPermission) {
			return ErrAccess
		}
	}
	for _, name := range []string{"objects", "refs"} {
		if errors.Is(unix.Access(filepath.Join(common, name), unix.X_OK), os.ErrPermission) {
			return ErrAccess
		}
	}
	return ErrUnsure
}

// enter fails if this user can neither list a directory nor reach what is in
// it. With children it tries the directories directly inside as well.
func enter(path string, children bool) error {
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	limit := 1
	if children {
		limit = 256
	}
	names, err := dir.Readdirnames(limit)
	if err != nil && err != io.EOF {
		return err
	}
	for _, name := range names {
		var st unix.Stat_t
		err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil && children && st.Mode&unix.S_IFMT == unix.S_IFDIR {
			err = enter(filepath.Join(path, name), false)
		}
		if err != nil && !gone(err) {
			return err
		}
	}
	return nil
}
