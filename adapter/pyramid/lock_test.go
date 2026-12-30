package pyramid

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const selectionMarker = "model-runs/reselection.pending.json"

// observe records names, content, modes, sizes, inodes and both clocks. The
// production inventory is not used, since it is part of what is under test.
func observe(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	must(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		b.WriteString(strings.Join([]string{path, info.Mode().String(), info.ModTime().Format(time.RFC3339Nano)}, " "))
		b.WriteString(" " + time.Unix(0, changeTime(st)).UTC().Format(time.RFC3339Nano))
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			b.Write(data)
		}
		b.WriteString("\n")
		return nil
	}))
	return b.String()
}

// Another process would open the lock separately, exactly like this.
func flock(t *testing.T, cfg Config, how int) (*os.File, error) {
	t.Helper()
	f, err := os.Open(filepath.Join(cfg.Root, ".pyramid/lock"))
	must(t, err)
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func TestReleaseCapabilities(t *testing.T) {
	for _, test := range []struct {
		name, version, extra string
		drop                 string
		want                 error
		guarded              bool
	}{
		{"released", "5.3.0", "", "", nil, false},
		// Only the option itself promises an atomic reply, not a number.
		{"development", "5.3.0", "[--snapshot] [--after CURSOR]", "", nil, false},
		{"combined", "5.4.0", "{reselect} [--snapshot]", "", nil, true},
		{"other-option", "5.3.0", "[--snapshot-dir DIR] [--no-snapshot]", "", nil, false},
		{"main", "5.4.0", "{reselect}", "", nil, true},
		// A development build keeps the previous number after the command
		// appeared. A later release may no longer mention it by this name.
		{"unreleased", "5.3.0", "{catalog,select,reselect}", "", nil, true},
		{"renamed", "5.4.0", "", "", nil, true},
		{"previous", "5.2.0", "", "", ErrRuntime, false},
		{"next-patch", "5.4.1", "{reselect}", "", ErrRuntime, false},
		{"next", "5.5.0", "{reselect}", "", ErrRuntime, false},
		{"unversioned", "", "", "", ErrRuntime, false},
		{"without-frontier", "5.4.0", "{reselect}", "--parallel-ready", ErrRuntime, false},
		{"without-status", "5.3.0", "", "--status", ErrRuntime, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := disposable(t)
			log := synthetic(t, cfg)
			write(t, filepath.Join(cfg.Runtime, ".codex-plugin/plugin.json"), `{"name":"pyramid-task","version":"`+test.version+`"}`)
			log.extra = test.extra
			run := log.run
			if test.drop != "" {
				run = func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
					out, err := log.run(ctx, cmd)
					return []byte(strings.ReplaceAll(string(out), "["+test.drop, "[--absent")), err
				}
			}
			r, err := bind(t.Context(), cfg, run)
			if err != test.want {
				t.Fatalf("unexpected result %v", err)
			}
			if known := test.version == "5.3.0" || test.version == "5.4.0"; known != (len(log.probes) > 0) || len(log.calls) != 0 {
				t.Fatalf("unexpected launches %v %v", log.probes, log.calls)
			}
			if err == nil && r.repairs != test.guarded {
				t.Fatalf("repairing reads expected %t", test.guarded)
			}
			if err == nil && r.snapshot != strings.Contains(test.extra, "[--snapshot]") {
				t.Fatal("wrong kind of reply expected")
			}
			// The answer is attached to these exact files.
			before := len(log.probes)
			if _, err := bind(t.Context(), cfg, run); err != test.want || len(log.probes) != before {
				t.Fatal("asked the same installation again")
			}
			write(t, filepath.Join(cfg.Runtime, "scripts/extra.py"), "# update\n")
			if _, err := bind(t.Context(), cfg, run); err != test.want || (len(log.probes) > before) != (before > 0) {
				t.Fatal("kept an answer across an update")
			}
		})
	}
}

// A failed start says nothing about the commands. Ask again next time.
func TestCapabilityFailure(t *testing.T) {
	cfg := disposable(t)
	log := synthetic54(t, cfg)
	fail := true
	run := func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
		if fail && cmd.Path != "/usr/bin/git" {
			return nil, ErrInvalid
		}
		return log.run(ctx, cmd)
	}
	if _, err := bind(t.Context(), cfg, run); err != ErrRuntime {
		t.Fatalf("unexpected result %v", err)
	}
	fail = false
	if _, err := bind(t.Context(), cfg, run); err != nil {
		t.Fatal(err)
	}
	// An installation replaced while it answers must not lend its answer.
	write(t, filepath.Join(cfg.Runtime, "scripts/pyramid.py"), "# second\n")
	if _, err := bind(t.Context(), cfg, func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
		out, err := log.run(ctx, cmd)
		if slices.Contains(cmd.Args, "models") {
			write(t, filepath.Join(cfg.Runtime, "scripts/pyramid.py"), "# third\n")
		}
		return out, err
	}); err != ErrChanged {
		t.Fatalf("unexpected result %v", err)
	}
}

func TestQueriesShareTheLock(t *testing.T) {
	cfg := disposable(t)
	log := synthetic54(t, cfg)
	before := observe(t, cfg.Root)
	held := 0
	log.respond = func(name string) string {
		if f, err := flock(t, cfg, syscall.LOCK_EX); err == nil {
			f.Close()
			t.Errorf("a writer could start during %s", name)
		}
		// Other observers and Core's own readers must not be shut out.
		f, err := flock(t, cfg, syscall.LOCK_SH)
		must(t, err)
		f.Close()
		held++
		return replay(name)
	}
	view := log.poll(log.reader(), 5)
	f, err := flock(t, cfg, syscall.LOCK_EX)
	if err != nil {
		t.Fatal("lock not released after the read")
	}
	f.Close()
	if held != 5 || view.Context.GraphVersion != 3 || before != observe(t, cfg.Root) {
		t.Fatal("incomplete or modifying read")
	}

	// 5.3.0 never repairs on a read. Its projects may lack the file.
	cfg = disposable(t)
	log = synthetic(t, cfg)
	log.poll(log.reader(), 5)
	if _, err := os.Lstat(filepath.Join(cfg.Root, ".pyramid/lock")); !os.IsNotExist(err) {
		t.Fatal("created a lock file")
	}
}

func TestLockRefusals(t *testing.T) {
	lock := func(c Config) string { return filepath.Join(c.Root, ".pyramid/lock") }
	for _, test := range []struct {
		name string
		edit func(*testing.T, Config)
		want error
	}{
		{"missing", func(t *testing.T, c Config) { must(t, os.Remove(lock(c))) }, ErrUnlocked},
		{"directory", func(t *testing.T, c Config) { must(t, os.Remove(lock(c))); must(t, os.Mkdir(lock(c), 0700)) }, ErrScope},
		{"held", func(t *testing.T, c Config) {
			f, err := flock(t, c, syscall.LOCK_EX)
			must(t, err)
			t.Cleanup(func() { f.Close() })
		}, ErrBusy},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := disposable(t)
			log := synthetic54(t, cfg)
			test.edit(t, cfg)
			before := observe(t, cfg.Root)
			r := log.reader()
			start := time.Now()
			rejected(t, r, test.want)
			if took := time.Since(start); took > 2*time.Second {
				t.Fatalf("waited %v", took)
			}
			if len(log.calls) != 0 || before != observe(t, cfg.Root) {
				t.Fatal("started a query or changed the project")
			}
		})
	}
	// An ordinary commit is over before the retries are.
	cfg := disposable(t)
	log := synthetic54(t, cfg)
	r := log.reader()
	f, err := flock(t, cfg, syscall.LOCK_EX)
	must(t, err)
	time.AfterFunc(60*time.Millisecond, func() { f.Close() })
	log.poll(r, 5)
}

// Each marker is only ever present under the exclusive lock. With the lock
// free the change was cut short. While it is held, the writer is still there.
func TestUnfinishedChange(t *testing.T) {
	for _, release := range []func(*testing.T, Config) *trace{synthetic, synthetic54} {
		for _, name := range []string{selectionMarker, "local-v1/switch.json", "history/transaction.json"} {
			cfg := disposable(t)
			log := release(t, cfg)
			write(t, filepath.Join(cfg.Root, ".pyramid/lock"), "")
			r := log.reader()
			healthy, err := Probe(t.Context(), cfg)
			must(t, err)
			// Damaged content is unfinished as well.
			marker := filepath.Join(cfg.Root, ".pyramid", name)
			write(t, marker, "{")
			before := observe(t, cfg.Root)
			f, err := flock(t, cfg, syscall.LOCK_EX)
			must(t, err)
			rejected(t, r, ErrBusy)
			f.Close()
			_, err = r.Read(t.Context(), fixedClock)
			if !errors.Is(err, ErrRecovery) || errors.Is(err, ErrBusy) || !strings.Contains(Diagnosis(err), "Pyramid Task") {
				t.Fatalf("%s: unexpected result %v", name, err)
			}
			if _, err := bind(t.Context(), cfg, log.run); !errors.Is(err, ErrRecovery) {
				t.Fatalf("%s: bound to an unfinished change: %v", name, err)
			}
			if now, err := Probe(t.Context(), cfg); !errors.Is(err, ErrRecovery) || healthy.Workspace == "" || now.Workspace != healthy.Workspace {
				t.Fatalf("%s: probe missed an unfinished change or its plan: %v", name, err)
			}
			if len(log.calls) != 0 || before != observe(t, cfg.Root) {
				t.Fatalf("%s: started a query or changed the project", name)
			}
			// Without the lock file nobody can tell the two apart.
			must(t, os.Remove(filepath.Join(cfg.Root, ".pyramid/lock")))
			rejected(t, r, ErrUnlocked)
			write(t, filepath.Join(cfg.Root, ".pyramid/lock"), "")
			must(t, os.Remove(marker))
			log.poll(r, 5)
		}
	}
}

// Core never does this. An editor, a restored backup or a second copy can.
func TestMarkerDuringQuery(t *testing.T) {
	cfg := disposable(t)
	log := synthetic54(t, cfg)
	marker := filepath.Join(cfg.Root, ".pyramid", selectionMarker)
	stopped := make(chan struct{})
	r, err := bind(t.Context(), cfg, func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
		if !slices.Contains(cmd.Args, "--status") {
			return log.run(ctx, cmd)
		}
		// Core now waits for the exclusive lock, which this process bars.
		write(t, marker, "{}")
		<-ctx.Done()
		if f, err := flock(t, cfg, syscall.LOCK_EX); err == nil {
			f.Close()
			t.Error("released the lock before the query ended")
		}
		close(stopped)
		return nil, ctx.Err()
	})
	must(t, err)
	start := time.Now()
	rejected(t, r, ErrChanged)
	<-stopped
	if took := time.Since(start); took > 2*time.Second || !slices.Equal(log.calls, []string{"validate"}) {
		t.Fatalf("waited %v after %v", took, log.calls)
	}
	if _, err := r.Read(t.Context(), fixedClock); !errors.Is(err, ErrRecovery) {
		t.Fatalf("unexpected result %v", err)
	}
}

// Losing sight of the marker meanwhile is a denial, not a change.
func TestDeniedDuringQuery(t *testing.T) {
	cfg := disposable(t)
	log := synthetic54(t, cfg)
	runs := filepath.Join(cfg.Root, ".pyramid/model-runs")
	must(t, os.MkdirAll(runs, 0700))
	var restore func()
	r, err := bind(t.Context(), cfg, func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
		if !slices.Contains(cmd.Args, "--status") {
			return log.run(ctx, cmd)
		}
		restore = deny(t, runs)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	must(t, err)
	rejected(t, r, ErrAccess)
	restore()
}

// Denied access must not look like a missing marker or an empty project.
func TestUnreadableMetadata(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not bind root")
	}
	for _, name := range []string{"", "model-runs", "local-v1", "history"} {
		cfg := disposable(t)
		log := synthetic54(t, cfg)
		dir := filepath.Join(cfg.Root, ".pyramid", name)
		must(t, os.MkdirAll(dir, 0700))
		r := log.reader()
		must(t, os.Chmod(dir, 0))
		t.Cleanup(func() { os.Chmod(dir, 0700) })
		rejected(t, r, ErrAccess)
		if len(log.calls) != 0 {
			t.Fatal("queried an unreadable project")
		}
		must(t, os.Chmod(dir, 0700))
		log.poll(r, 5)
	}
}

func TestDiagnosisIsFixedText(t *testing.T) {
	private := &os.PathError{Op: "open", Path: "/PRIVATE", Err: errors.New("denied")}
	for _, err := range []error{private, context.DeadlineExceeded, nil} {
		if text := Diagnosis(err); text != "" {
			t.Fatalf("unexpected text %q", text)
		}
	}
	if Diagnosis(ErrUnlocked) == "" || Diagnosis(errModels) == Diagnosis(errStorage) || Diagnosis(ErrAccess) == Diagnosis(ErrScope) {
		t.Fatal("missing guidance")
	}
}
