package refresh

import "golang.org/x/sys/unix"

type watcher struct{ fd int }

func watch(paths []target) *watcher {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil
	}
	const mask = unix.IN_CREATE | unix.IN_DELETE | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF |
		unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_MODIFY | unix.IN_ATTRIB | unix.IN_DONT_FOLLOW
	for _, p := range paths {
		// A missing or inaccessible target is covered by reconciliation.
		_, _ = unix.InotifyAddWatch(fd, p.path, mask)
	}
	return &watcher{fd}
}

func (w *watcher) dirty() bool {
	// Even a single IN_Q_OVERFLOW record triggers full reconciliation.
	var buf [4096]byte
	_, err := unix.Read(w.fd, buf[:])
	return err != unix.EAGAIN && err != unix.EINTR
}

func (w *watcher) close() { _ = unix.Close(w.fd) }
