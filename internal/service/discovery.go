package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/protocol"
)

const (
	directory  = ".pyramid-monitor"
	socketName = "monitord.sock"
	routeName  = "orca-v1.json"
)

func owned(info os.FileInfo) bool {
	return info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func privateDir(dir string) (os.FileInfo, error) {
	path, err := filepath.EvalSymlinks(dir)
	if err != nil || path != dir || !filepath.IsAbs(path) || len(filepath.Join(dir, socketName)) > 103 {
		return nil, store.ErrState
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode() != os.ModeDir|0700 || !owned(info) {
		return nil, store.ErrState
	}
	return info, nil
}

// Prepare creates only the service's private directory. The caller must open
// the registry there and retain its exclusive lock until Serve returns.
func Prepare(home string) (string, error) {
	path, err := filepath.EvalSymlinks(home)
	dir := filepath.Join(home, directory)
	if err != nil || !filepath.IsAbs(home) || home != path || len(filepath.Join(dir, socketName)) > 103 {
		return "", store.ErrState
	}
	for p := home; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(filepath.Join(p, ".git")); !errors.Is(err, os.ErrNotExist) {
			return "", store.ErrState
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", store.ErrState
	}
	_, err = privateDir(dir)
	return dir, err
}

func sameUser(conn *net.UnixConn) bool {
	fd, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var ok bool
	err = fd.Control(func(fd uintptr) { ok = peerIs(int(fd), uint32(os.Geteuid())) })
	return err == nil && ok
}

func safeSocket(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode() != os.ModeSocket|0600 || !owned(info) {
		return nil, store.ErrState
	}
	return info, nil
}

// Remove only a dead, owned socket while holding the registry lock. Do
// not let a second listener displace an active service or an unrelated file.
func listen(dir string) (*net.UnixListener, func(), error) {
	path := filepath.Join(dir, socketName)
	if old, err := safeSocket(path); err == nil {
		c, dialErr := net.DialTimeout("unix", path, 300*time.Millisecond)
		if c != nil {
			c.Close()
		}
		current, err := safeSocket(path)
		if !errors.Is(dialErr, syscall.ECONNREFUSED) || err != nil || !os.SameFile(old, current) || os.Remove(path) != nil {
			return nil, nil, store.ErrState
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, store.ErrState
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, nil, store.ErrState
	}
	ln.SetUnlinkOnClose(false)
	info, err := os.Lstat(path)
	cleanup := func() {
		ln.Close()
		if now, e := os.Lstat(path); e == nil && info != nil && os.SameFile(info, now) {
			os.Remove(path)
		}
	}
	if err != nil || info.Mode().Type() != os.ModeSocket || !owned(info) || os.Chmod(path, 0600) != nil {
		cleanup()
		return nil, nil, store.ErrState
	}
	return ln, cleanup, nil
}

type route struct {
	Root string `json:"root"`
	Dev  string `json:"dev"`
	Ino  string `json:"ino"`
	ID   string `json:"worktree_id"`
}

func routeFor(r *store.Registration) (route, error) {
	info, err := os.Lstat(r.Root())
	if err != nil || !info.IsDir() || !utf8.ValidString(r.Root()) {
		return route{}, store.ErrScope
	}
	st := info.Sys().(*syscall.Stat_t)
	return route{r.Root(), strconv.FormatUint(uint64(st.Dev), 10), strconv.FormatUint(st.Ino, 10), r.ID()}, nil
}

// publish runs under the registration lock. No paths or file identities
// are ever accepted from a peer, or returned on the socket.
func (s *Server) publish() error {
	current, err := privateDir(s.dir)
	if err != nil || !os.SameFile(s.pinned, current) {
		return store.ErrState
	}
	routes := make([]route, 0, len(s.grants))
	for _, g := range s.grants {
		routes = append(routes, g.route)
	}
	slices.SortFunc(routes, func(a, b route) int { return strings.Compare(a.Root, b.Root) })
	body, err := json.Marshal(struct {
		Version int     `json:"version"`
		Routes  []route `json:"routes"`
	}{1, routes})
	if err != nil || len(body) > protocol.MaxBody {
		return store.ErrState
	}
	tmp, err := os.CreateTemp(s.dir, ".routes-*")
	if err != nil {
		return store.ErrState
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(body)
	if errors.Join(writeErr, tmp.Chmod(0600), tmp.Sync(), tmp.Close()) != nil ||
		os.Rename(tmp.Name(), filepath.Join(s.dir, routeName)) != nil {
		return store.ErrState
	}
	s.published = body
	return nil
}

// Even a forged hint that splices the ID of another active grant into a
// valid route must fail closed. The hint can veto delivery, never grant it.
func (s *Server) intact() bool {
	current, err := privateDir(s.dir)
	if err != nil || !os.SameFile(s.pinned, current) {
		return false
	}
	path := filepath.Join(s.dir, routeName)
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != 0600 || !owned(info) || info.Sys().(*syscall.Stat_t).Nlink != 1 ||
		info.Size() != int64(len(s.published)) {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(f, protocol.MaxBody+1))
	return err == nil && bytes.Equal(body, s.published)
}
