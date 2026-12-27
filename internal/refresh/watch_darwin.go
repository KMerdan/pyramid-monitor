package refresh

import "golang.org/x/sys/unix"

type watcher struct {
	fd    int
	files []int
}

func watch(paths []target) *watcher {
	fd, err := unix.Kqueue()
	if err != nil {
		return nil
	}
	unix.CloseOnExec(fd)
	w := &watcher{fd: fd}
	// Watch only inventoried nodes. Never implicitly open every child in a
	// directory, which can exhaust the user's file descriptors on macOS.
	for _, p := range paths {
		f, err := unix.Open(p.path, unix.O_EVTONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.EMFILE || err == unix.ENFILE {
			w.close()
			return nil
		}
		if err != nil {
			continue
		}
		var change unix.Kevent_t
		unix.SetKevent(&change, f, unix.EVFILT_VNODE, unix.EV_ADD|unix.EV_CLEAR)
		change.Fflags = unix.NOTE_DELETE | unix.NOTE_WRITE | unix.NOTE_ATTRIB | unix.NOTE_RENAME | unix.NOTE_REVOKE
		if _, err := unix.Kevent(fd, []unix.Kevent_t{change}, nil, nil); err != nil {
			_ = unix.Close(f)
			continue
		}
		w.files = append(w.files, f)
	}
	return w
}

func (w *watcher) dirty() bool {
	var events [1]unix.Kevent_t
	n, err := unix.Kevent(w.fd, nil, events[:], &unix.Timespec{})
	return n > 0 || err != nil && err != unix.EINTR
}

func (w *watcher) close() {
	_ = unix.Close(w.fd)
	for _, f := range w.files {
		_ = unix.Close(f)
	}
}
