package history

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/KMerdan/pyramid-monitor/engine/usage"
	"golang.org/x/sys/unix"
)

const (
	rowLimit   = 60000
	entryLimit = 32768
	fileLimit  = 512 << 20
)

var ErrSource = errors.New("history requires a trusted local source outside registered checkouts")

// A Source is one explicitly approved transcript directory or database.
// The hook's authorization and account path never imply this permission.
type Source struct{ Kind, Path string }
type location struct {
	Source
	pinned os.FileInfo
}
type signature struct {
	dev, ino      uint64
	size, sec, ns int64
}
type cacheKey struct{ source, path string }
type file struct {
	cacheKey
	data, wal signature
}
type cached struct {
	file
	batch
}

type Collector struct {
	mu        sync.Mutex
	locations []location
	projects  map[string]string
	cache     map[cacheKey]cached
	views     map[string]View
	stamp     [32]byte
}

// View is immutable after publication. It contains no filenames or text.
type View struct {
	Stamp   [32]byte
	aliases map[string][]string
	Rows    []usage.Evidence
	Partial bool
}

func New(sources []Source, projects map[string]string) (*Collector, error) {
	c := &Collector{projects: maps.Clone(projects)}
	if len(sources) == 0 || len(sources) > 16 || len(projects) == 0 {
		return nil, ErrSource
	}
	for _, s := range sources {
		if s.Kind != "codex" && s.Kind != "claude" && s.Kind != "opencode" {
			return nil, ErrSource
		}
		if !filepath.IsAbs(s.Path) || filepath.Clean(s.Path) != s.Path {
			return nil, ErrSource
		}
		for root := range projects {
			a, _ := filepath.Rel(root, s.Path)
			b, _ := filepath.Rel(s.Path, root)
			if filepath.IsLocal(a) || filepath.IsLocal(b) {
				return nil, ErrSource
			}
		}
		loc := location{Source: s}
		info, err := loc.check()
		if err != nil {
			return nil, err
		}
		loc.pinned = info
		for _, other := range c.locations {
			if os.SameFile(info, other.pinned) {
				return nil, ErrSource
			}
		}
		c.locations = append(c.locations, loc)
	}
	return c, nil
}

func (s location) check() (os.FileInfo, error) {
	canonical, err := filepath.EvalSymlinks(s.Path)
	if err != nil || canonical != s.Path {
		return nil, ErrSource
	}
	info, err := os.Lstat(s.Path)
	if err != nil || s.pinned != nil && !os.SameFile(s.pinned, info) {
		return nil, ErrSource
	}
	var st unix.Stat_t
	if unix.Lstat(s.Path, &st) != nil || !allowed(&st, s.Kind != "opencode") {
		return nil, ErrSource
	}
	return info, nil
}
func allowed(st *unix.Stat_t, dir bool) bool {
	if int(st.Uid) != os.Geteuid() || st.Mode&0022 != 0 {
		return false
	}
	if dir {
		return st.Mode&unix.S_IFMT == unix.S_IFDIR
	}
	return st.Mode&unix.S_IFMT == unix.S_IFREG && st.Nlink == 1
}
func sig(st *unix.Stat_t) signature {
	return signature{uint64(st.Dev), uint64(st.Ino), st.Size, st.Ctim.Sec, st.Ctim.Nsec}
}

type inventory struct {
	files     []file
	partial   bool
	remaining int
}

// Walk relative to opened directories. Refuse links, special files, and
// paths writable by other users at every level.
func (l *inventory) walk(ctx context.Context, source, path string, d *os.File, depth int) error {
	for {
		entries, err := d.ReadDir(128)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			l.remaining--
			if l.remaining < 0 {
				return ErrSource
			}
			name := entry.Name()
			dir := entry.IsDir()
			if !dir && !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			var st unix.Stat_t
			if unix.Fstatat(int(d.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || !allowed(&st, dir) {
				l.partial = true
				continue
			}
			full := filepath.Join(path, name)
			if !dir {
				if st.Size > fileLimit {
					l.partial = true
					continue
				}
				l.files = append(l.files, file{cacheKey: cacheKey{source, full}, data: sig(&st)})
				continue
			}
			if depth >= 12 {
				l.partial = true
				continue
			}
			fd, err := unix.Openat(int(d.Fd()), name, unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
			if err != nil {
				l.partial = true
				continue
			}
			sub := os.NewFile(uintptr(fd), full)
			err = l.walk(ctx, source, full, sub, depth+1)
			sub.Close()
			if err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return ErrSource
		}
	}
}

func (l *inventory) add(ctx context.Context, s location) error {
	if _, err := s.check(); err != nil {
		return err
	}
	if s.Kind == "opencode" {
		f := file{cacheKey: cacheKey{s.Kind, s.Path}}
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			var st unix.Stat_t
			err := unix.Lstat(s.Path+suffix, &st)
			if suffix != "" && os.IsNotExist(err) {
				continue
			}
			if err != nil || !allowed(&st, false) {
				return ErrSource
			}
			if suffix == "" {
				f.data = sig(&st)
			}
			if suffix == "-wal" {
				f.wal = sig(&st)
			}
		}
		l.files = append(l.files, f)
		return nil
	}
	d, err := os.Open(s.Path)
	if err != nil {
		return ErrSource
	}
	defer d.Close()
	if st, err := d.Stat(); err != nil || !os.SameFile(st, s.pinned) {
		return ErrSource
	}
	return l.walk(ctx, s.Kind, s.Path, d, 0)
}

func (f file) read(ctx context.Context, projects map[string]string) (batch, error) {
	if f.source == "opencode" {
		return database(ctx, f.path, projects)
	}
	if p, err := filepath.EvalSymlinks(f.path); err != nil || p != f.path {
		return batch{}, ErrSource
	}
	fd, err := unix.Open(f.path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return batch{}, ErrSource
	}
	handle := os.NewFile(uintptr(fd), f.path)
	defer handle.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || !allowed(&st, false) || sig(&st) != f.data {
		return batch{}, ErrSource
	}
	return parse(ctx, io.LimitReader(handle, st.Size), f.source, projects)
}

// Forget removes a withdrawn grant from future parses and discards cached
// rows. Subsequent requests rebuild only the remaining live grants.
func (c *Collector) Forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for root, project := range c.projects {
		if project == id {
			delete(c.projects, root)
			c.views = nil
			c.cache = nil
			return
		}
	}
}

// Scan shares one incremental file index across grants. A changed file
// replaces its entire contribution, including after truncate or deletion.
// A per-worktree stamp prevents unrelated sessions from waking subscribers.
func (c *Collector) Scan(ctx context.Context, id string) (View, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return View{}, err
	}
	l := inventory{remaining: entryLimit}
	for _, s := range c.locations {
		if err := l.add(ctx, s); err != nil {
			if ctx.Err() != nil {
				return View{}, ctx.Err()
			}
			// Withdraw unreadable sources. Retry on the next probe.
			l.partial = true
		}
	}
	slices.SortFunc(l.files, func(a, b file) int { return strings.Compare(a.path, b.path) })
	h := sha256.New()
	fmt.Fprint(h, l.partial)
	for _, f := range l.files {
		fmt.Fprintf(h, "%q %q %v %v\n", f.source, f.path, f.data, f.wal)
	}
	var stamp [32]byte
	h.Sum(stamp[:0])
	if c.views != nil && stamp == c.stamp {
		return c.views[id], nil
	}
	next := make(map[cacheKey]cached)
	byProject := map[string][]usage.Evidence{}
	affected := map[string]bool{}
	n := 0
	retry := false
	for _, f := range l.files {
		if err := ctx.Err(); err != nil {
			return View{}, err
		}
		v, ok := c.cache[f.cacheKey]
		if !ok || v.file != f {
			b, err := f.read(ctx, c.projects)
			if err != nil {
				l.partial = true
				retry = true
				continue
			}
			v = cached{f, b}
		}
		if n+len(v.rows) > rowLimit {
			l.partial = true
			break
		}
		n += len(v.rows)
		next[f.cacheKey] = v
		l.partial = l.partial || v.partial
		maps.Copy(affected, v.affected)
		for _, r := range v.rows {
			byProject[r.WorktreeID] = append(byProject[r.WorktreeID], r)
		}
	}
	if err := ctx.Err(); err != nil {
		return View{}, err
	}
	views := map[string]View{}
	for _, project := range c.projects {
		v := normalize(byProject[project])
		v.Partial = v.Partial || l.partial || affected[project]
		h.Reset()
		fmt.Fprint(h, v.Partial)
		for _, r := range v.Rows {
			fmt.Fprintf(h, "%v\n", r)
		}
		for _, key := range slices.Sorted(maps.Keys(v.aliases)) {
			fmt.Fprintf(h, "%s %v\n", key, v.aliases[key])
		}
		h.Sum(v.Stamp[:0])
		views[project] = v
	}
	c.views, c.stamp, c.cache = views, stamp, next
	if retry {
		c.stamp = [32]byte{}
	}
	return views[id], nil
}
