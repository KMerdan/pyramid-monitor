package refresh

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// A note shows later that a permission was taken away and given back. Core and
// Git run on their own. They call a file that they may not open missing or
// damaged, or answer without it, and by the time that somebody looks why, it
// can be open again. What remains is another change time on the same content.
// Whoever writes, renames or links something leaves more than that.
type note struct {
	device, inode, links uint64
	size                 int64
	written              unix.Timespec
	dir                  bool
	changed              unix.Timespec
}

type notes map[string]note

func (n notes) add(path string, st *unix.Stat_t) {
	n[path] = note{uint64(st.Dev), uint64(st.Ino), uint64(st.Nlink), st.Size, st.Mtim, st.Mode&unix.S_IFMT == unix.S_IFDIR, st.Ctim}
}

// look adds the paths that exist. One that cannot be looked up is missing for
// now, but then a directory above it has changed.
func (n notes) look(paths ...string) {
	for _, path := range paths {
		var st unix.Stat_t
		if unix.Lstat(path, &st) == nil {
			n.add(path, &st)
		}
	}
}

// again looks at the same paths now.
func (n notes) again() notes {
	later := notes{}
	for path := range n {
		later.look(path)
	}
	return later
}

// within returns the notes on a directory and everything in it.
func (n notes) within(dir string) notes {
	some := notes{}
	for path, note := range n {
		if path == dir || strings.HasPrefix(path, dir+"/") {
			some[path] = note
		}
	}
	return some
}

// rewritten tells whether any file was written, removed or gave way to another
// one, except in the given directory. Nobody knows whether it could be read all
// the time then.
func (n notes) rewritten(later notes, except string) bool {
	for path, old := range n {
		if now := later[path]; !old.dir && now != old && !strings.HasPrefix(path, except+"/") {
			return true
		}
	}
	return false
}

// way adds a path and every directory that leads to it.
func (n notes) way(path string) {
	for ; path != ""; path = filepath.Dir(path) {
		n.look(path)
		if path == filepath.Dir(path) {
			return
		}
	}
}

// touched tells whether anything that counts has only its change time altered.
func (n notes) touched(later notes, counts func(string, note) bool) bool {
	for path, old := range n {
		now, ok := later[path]
		if !ok || now.changed == old.changed {
			continue
		}
		old.changed = now.changed
		if old == now && (counts == nil || counts(path, now)) {
			return true
		}
	}
	return false
}
