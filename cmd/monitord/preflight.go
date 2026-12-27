package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/KMerdan/pyramid-monitor/internal/store"
	"golang.org/x/sys/unix"
)

var grantName = regexp.MustCompile(`^[a-f0-9]{32}$`)

// Exercise this executable's real migrations and grant checks on an isolated
// copy. Keep the service's directory lock until the copy is gone. Never move
// a backup over a live grant or restore permissions from a previous version.
func preflight(ctx context.Context, dir string, grants []grant) error {
	lock, err := os.Open(dir)
	if err != nil {
		return store.ErrState
	}
	defer lock.Close()
	if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return errors.New("stop the running service before preflight")
	}
	tmp, err := os.MkdirTemp(dir, ".preflight-")
	if err != nil {
		return store.ErrState
	}
	defer os.RemoveAll(tmp)
	// A disabled or unrelated history must not block an authorized service.
	names := []string{"registry"}
	for _, g := range grants {
		if !grantName.MatchString(g.id) {
			return store.ErrScope
		}
		names = append(names, g.id)
	}
	for _, base := range names {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal", ".retired"} {
			if err := ctx.Err(); err != nil {
				return err
			}
			err := copyDatabase(dir, tmp, base+".sqlite"+suffix)
			if err != nil && !(suffix != "" && os.IsNotExist(err)) {
				return store.ErrState
			}
		}
	}
	registry, err := store.Open(ctx, tmp)
	if err != nil {
		return store.ErrState
	}
	defer registry.Close()
	for _, g := range grants {
		reg, err := registry.Resume(ctx, g.id, g.root)
		if err != nil {
			return store.ErrScope
		}
		if _, err := reg.Snapshot(ctx); err != nil {
			return store.ErrState
		}
	}
	return nil
}

func copyDatabase(dir, tmp, name string) error {
	source, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return store.ErrState
	}
	st := info.Sys().(*syscall.Stat_t)
	if st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return store.ErrState
	}
	dest, err := os.OpenFile(filepath.Join(tmp, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dest, source)
	return errors.Join(err, dest.Close())
}
