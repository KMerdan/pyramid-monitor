package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Readable looks one level into the metadata and opens no file. A denial there
// is counted and never ends the grant.
func TestReadableMetadata(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	ctx := t.Context()
	main, _ := worktrees(t)
	outside := filepath.Join(filepath.Dir(main.Root), "outside")
	meta := filepath.Join(main.Root, main.Metadata)
	must(t, os.MkdirAll(filepath.Join(outside, "one"), 0700))
	must(t, os.MkdirAll(filepath.Join(meta, "history/records"), 0700))
	must(t, os.MkdirAll(filepath.Join(meta, "events"), 0700))
	must(t, os.WriteFile(filepath.Join(meta, "events/one"), nil, 0600))
	must(t, os.Symlink(outside, filepath.Join(meta, "elsewhere")))
	must(t, unix.Mkfifo(filepath.Join(meta, "pipe"), 0600))
	r := register(t, open(t, temp(t)), main)
	must(t, r.Readable(ctx))
	for _, test := range []struct {
		path   string
		mode   os.FileMode
		denied bool
	}{
		{"", 0, true}, {"", 0300, true}, {"", 0600, true}, {"", 0500, false},
		{"events", 0, true}, {"events", 0300, true}, {"events", 0600, true}, {"events", 0500, false},
		{"history", 0, true}, {"history", 0600, true},
		{"history/records", 0, false}, {"plan", 0, false}, {"events/one", 0, false}, {"elsewhere", 0, false},
	} {
		path, count := filepath.Join(meta, test.path), r.Denials()
		if test.path == "elsewhere" {
			path = outside // that link leads out of the project
		}
		info, err := os.Lstat(path)
		must(t, err)
		t.Cleanup(func() { os.Chmod(path, info.Mode()) })
		must(t, os.Chmod(path, test.mode))
		checked, err := r.Check(ctx), r.Readable(ctx)
		must(t, os.Chmod(path, info.Mode()))
		if checked != nil || test.denied != (err == ErrAccess) || !test.denied && err != nil {
			t.Errorf("%q with mode %o gave %v, %v", test.path, test.mode, checked, err)
		}
		if counted := r.Denials() - count; counted != 1 && test.denied || counted != 0 && !test.denied {
			t.Errorf("%q with mode %o counted %d denials", test.path, test.mode, counted)
		}
		must(t, r.Readable(ctx))
	}
	must(t, os.RemoveAll(filepath.Join(meta, "events")))
	must(t, r.Readable(ctx)) // nothing there is not a denial

	// A denied checkout counts wherever it shows. A replacement ends the grant.
	count := r.Denials()
	must(t, os.Chmod(main.Root, 0))
	first, second := r.Check(ctx), r.Readable(ctx)
	must(t, os.Chmod(main.Root, 0700))
	if first != ErrAccess || second != ErrAccess || r.Denials() != count+2 {
		t.Fatalf("a denied checkout gave %v, %v and %d denials", first, second, r.Denials()-count)
	}
	must(t, os.Rename(meta, meta+"-parked"))
	must(t, os.Mkdir(meta, 0))
	t.Cleanup(func() { os.Chmod(meta, 0700) })
	if err := r.Readable(ctx); !errors.Is(err, ErrScope) || r.Denials() != count+2 {
		t.Fatalf("a denied replacement gave %v", err)
	}
	assertClosed(t, r.Done())
}

// Running out of descriptors or processes says nothing about the checkout.
// Deny the use, keep the grant and check again. Earlier readings end with each
// check that could not tell.
func TestShortageKeepsTheGrant(t *testing.T) {
	ctx := t.Context()
	main, linked := worktrees(t)
	s := open(t, temp(t))
	a, b := register(t, s, main), register(t, s, linked)
	var limit unix.Rlimit
	must(t, unix.Getrlimit(unix.RLIMIT_NOFILE, &limit))
	low := limit
	low.Cur = 3 // open files stay open, no other can follow
	must(t, unix.Setrlimit(unix.RLIMIT_NOFILE, &low))
	var errs []error
	for _, r := range []*Registration{a, b} {
		_, err := s.Resume(ctx, r.ID(), r.Root())
		errs = append(errs, r.Check(ctx), r.Readable(ctx), err)
	}
	must(t, unix.Setrlimit(unix.RLIMIT_NOFILE, &limit))
	for _, err := range errs {
		if !errors.Is(err, ErrUnsure) || !unsure(err) {
			t.Errorf("a shortage gave %v", err)
		}
	}
	for _, r := range []*Registration{a, b} {
		if err := r.Readable(ctx); err != nil || r.Denials() != 3 {
			t.Errorf("no access after the shortage: %v, %d denials", err, r.Denials())
		}
	}
	for _, cause := range []error{unix.EMFILE, unix.EIO} {
		if err := refusal(&os.PathError{Err: cause}); err != ErrUnsure {
			t.Errorf("%v gave %v", cause, err)
		}
	}
}
