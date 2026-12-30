package store

import (
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

func birth(path string, info *syscall.Stat_t) (string, error) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME|unix.STATX_INO, &st); err != nil {
		return "", err
	}
	if st.Mask&unix.STATX_BTIME == 0 || st.Ino != info.Ino {
		return "", nil
	}
	return fmt.Sprintf("%d.%d", st.Btime.Sec, st.Btime.Nsec), nil
}
