package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var (
	releaseVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	binaries       = []string{"monitor", "monitord", "monitorctl"}
	badRelease     = errors.New("release checksum, architecture or version mismatch")
	unsafePath     = errors.New("unsafe or unexpected local installation file")
)

func owned(st os.FileInfo) bool {
	return st.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

// Check each existing path component before creating a child. Do not modify
// shared user directories or follow redirected package files.
func directory(path string, private bool) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return unsafePath
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || !owned(info) || info.Mode().Perm()&0022 != 0 || private && info.Mode().Perm() != 0700 {
		return unsafePath
	}
	return nil
}

func file(path string, limit int64, private bool) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !owned(st) || st.Sys().(*syscall.Stat_t).Nlink != 1 || st.Size() > limit ||
		st.Mode().Perm()&0022 != 0 || private && st.Mode().Perm() != 0600 {
		return nil, unsafePath
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) != st.Size() {
		return nil, unsafePath
	}
	return b, nil
}

// Complete and sync a new private file before publishing its name.
func atomicFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".monitor-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Match the exact manifest format from package_macos.py. During uninstall
// missing executables are allowed so cleanup can resume after an interruption.
// Never run a binary just to remove it.
func releaseFiles(dir, version string, uninstall bool) ([]string, error) {
	path, err := filepath.EvalSymlinks(dir)
	if err != nil || path != dir || !releaseVersion.MatchString(version) {
		return nil, badRelease
	}
	manifestPath := filepath.Join(dir, "SHA256SUMS")
	manifest, err := file(manifestPath, 1024, false)
	if err != nil {
		return nil, badRelease
	}
	lines := strings.Split(string(manifest), "\n")
	if len(lines) != len(binaries)+1 || lines[len(binaries)] != "" {
		return nil, badRelease
	}
	var files []string
	for i, name := range binaries {
		hash, field, ok := strings.Cut(lines[i], "  ")
		if !ok || field != name || len(hash) != 2*sha256.Size || strings.ToLower(hash) != hash {
			return nil, badRelease
		}
		expected, err := hex.DecodeString(hash)
		if err != nil {
			return nil, badRelease
		}
		path := filepath.Join(dir, name)
		data, err := file(path, 64<<20, false)
		if uninstall && os.IsNotExist(err) {
			continue
		}
		actual := sha256.Sum256(data)
		if err != nil || !bytes.Equal(expected, actual[:]) {
			return nil, badRelease
		}
		files = append(files, path)
	}
	// Keep the manifest until every matching executable is gone.
	return append(files, manifestPath), nil
}

type probeOutput []byte

func (b *probeOutput) Write(p []byte) (int, error) {
	if len(*b)+len(p) > 64<<10 {
		return 0, io.ErrShortWrite
	}
	*b = append(*b, p...)
	return len(p), nil
}

// Package probes need no user profile, project directory or service socket.
func probe(program, input string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = "/", []string{"LANG=C"}
	cmd.WaitDelay = time.Second
	cmd.Stdin = strings.NewReader(input)
	var out probeOutput
	cmd.Stdout = &out
	err := cmd.Run()
	return out, err
}

func verify(dir, version string) error {
	if _, err := releaseFiles(dir, version, false); err != nil {
		return err
	}
	for _, name := range binaries {
		out, err := probe(filepath.Join(dir, name), "", "--version")
		if err != nil || string(out) != fmt.Sprintf("%s %s (protocol 1.0)\n", name, version) {
			return badRelease
		}
	}
	return nil
}

// Staging and final version directories share a filesystem. A failed copy
// never changes the active program. A version cannot be republished in place.
func (m *manager) stage() error {
	if err := verify(m.bundle, m.version); err != nil {
		return err
	}
	dest := m.release(m.version)
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		if verify(dest, m.version) != nil {
			return badRelease
		}
		a, _ := file(filepath.Join(dest, "SHA256SUMS"), 1024, false)
		b, _ := file(filepath.Join(m.bundle, "SHA256SUMS"), 1024, false)
		if !bytes.Equal(a, b) {
			return badRelease
		}
		return nil
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, name := range append(binaries, "SHA256SUMS") {
		data, err := file(filepath.Join(m.bundle, name), 64<<20, false)
		if err != nil {
			return badRelease
		}
		mode := os.FileMode(0700)
		if name == "SHA256SUMS" {
			mode = 0600
		}
		if err = os.WriteFile(filepath.Join(tmp, name), data, mode); err != nil {
			return err
		}
	}
	if err := verify(tmp, m.version); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

func (m *manager) selectVersion(version string) error {
	tmp, err := os.MkdirTemp(m.base, ".select-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	link := filepath.Join(tmp, "current")
	if err := os.Symlink(filepath.Join("versions", version), link); err != nil {
		return err
	}
	return os.Rename(link, filepath.Join(m.base, "current"))
}
