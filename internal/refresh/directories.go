package refresh

import (
	"context"
	"errors"
	"os"

	"github.com/KMerdan/pyramid-monitor/internal/store"
	"golang.org/x/sys/unix"
)

// A full scan visits directories in preorder. Remember just their names,
// identities and change times so a timer can recheck the tree without
// enumerating its files. Only the first name is an absolute path.
type directory struct {
	name     string
	depth    int
	dev, ino uint64
	mode     uint32
	changed  unix.Timespec
}

func describe(name string, depth int, st *unix.Stat_t) directory {
	return directory{name, depth, uint64(st.Dev), uint64(st.Ino), uint32(st.Mode), st.Ctim}
}

// Reopen parents relative to their checked ancestors. A replaced directory
// (including a link), a new entry or a mode change requires a full pass.
// A denial immediately withdraws the reading.
func unchangedDirs(ctx context.Context, dirs []directory) (bool, error) {
	stack := []int{unix.AT_FDCWD}
	closeTo := func(depth int) {
		for len(stack) > depth+1 {
			unix.Close(stack[len(stack)-1])
			stack = stack[:len(stack)-1]
		}
	}
	defer closeTo(0)
	for i, d := range dirs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		closeTo(d.depth)
		parent := stack[d.depth]
		var st unix.Stat_t
		var err error
		if i+1 < len(dirs) && dirs[i+1].depth > d.depth {
			var fd int
			fd, err = unix.Openat(parent, d.name, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
			if err == nil {
				stack = append(stack, fd)
				err = unix.Fstat(fd, &st)
			}
		} else {
			err = unix.Fstatat(parent, d.name, &st, unix.AT_SYMLINK_NOFOLLOW)
		}
		if errors.Is(err, os.ErrPermission) {
			return false, store.ErrAccess
		}
		if err != nil || d != describe(d.name, d.depth, &st) {
			return false, nil
		}
	}
	return len(dirs) > 0, nil
}
