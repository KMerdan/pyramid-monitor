//go:build packaging && darwin

package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/store"
)

// Fake only the launchd domain. Never load a real job or consult a profile.
// Run the actual argument vector from the linted agent and real release tarballs.
type testDomain struct {
	t                   *testing.T
	home, plist, domain string
	daemon              *exec.Cmd
	failNext            bool
	starts              int
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func isolated(home string, program string, args ...string) *exec.Cmd {
	cmd := exec.Command(program, args...)
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "LANG=C"}
	cmd.Dir = home
	return cmd
}

func (d *testDomain) call(args ...string) (string, error) {
	t := d.t
	if args[0] == "print" {
		if len(args) != 2 || args[1] != d.domain+"/"+label {
			t.Fatal("wrong print scope")
		}
		if d.daemon == nil {
			return "", nil
		}
		return "path = " + d.plist, nil
	}
	if len(args) != 3 || args[1] != d.domain || args[2] != d.plist {
		t.Fatal("other job targeted")
	}
	if args[0] == "bootout" {
		d.stop(syscall.SIGTERM)
		return "", nil
	}
	if args[0] != "bootstrap" || d.daemon != nil {
		t.Fatal("duplicate bootstrap")
	}
	if d.failNext {
		d.failNext = false
		return "", errors.New("simulated bootstrap failure")
	}
	d.start()
	return "", nil
}

func (d *testDomain) start() {
	t := d.t
	must(t, isolated(d.home, "/usr/bin/plutil", "-lint", d.plist).Run())
	raw, err := isolated(d.home, "/usr/bin/plutil", "-convert", "json", "-o", "-", d.plist).Output()
	must(t, err)
	var spec struct {
		EnvironmentVariables map[string]string
		Label                string
		ProgramArguments     []string
		RunAtLoad, KeepAlive bool
		Umask                int
	}
	must(t, json.Unmarshal(raw, &spec))
	if spec.EnvironmentVariables["HOME"] != d.home || spec.Label != label || !spec.RunAtLoad || !spec.KeepAlive || spec.Umask != 63 || len(spec.ProgramArguments) != 4 ||
		spec.ProgramArguments[1] != "serve" || !strings.Contains(spec.ProgramArguments[3], "&") {
		t.Fatal("unexpected job")
	}
	d.daemon = isolated(d.home, spec.ProgramArguments[0], spec.ProgramArguments[1:]...)
	must(t, d.daemon.Start())
	d.starts++
}
func (d *testDomain) stop(sig syscall.Signal) {
	if d.daemon == nil {
		return
	}
	pid := d.daemon.Process.Pid
	must(d.t, d.daemon.Process.Signal(sig))
	done := make(chan error, 1)
	go func() { done <- d.daemon.Wait() }()
	select {
	case err := <-done:
		if sig == syscall.SIGTERM {
			must(d.t, err)
		}
	case <-time.After(10 * time.Second):
		d.daemon.Process.Kill()
		d.t.Fatal("daemon did not release resources")
	}
	d.daemon = nil
	if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		d.t.Fatal("process survived shutdown")
	}
}

func bundle(t *testing.T, v string) string {
	base := os.Getenv("MONITOR_TEST_PACKAGES")
	if !filepath.IsAbs(base) {
		t.Fatal("provide an absolute MONITOR_TEST_PACKAGES fixture path")
	}
	dir := filepath.Join(base, "pyramid-monitor-"+v+"-darwin-"+runtime.GOARCH)
	must(t, verify(dir, v))
	return dir
}

func TestVersionedAgentLifecycle(t *testing.T) {
	home := tempHome(t)
	v1, v2 := bundle(t, "v0.13.0"), bundle(t, "v0.13.1")
	d := &testDomain{t: t, home: home}
	m := newManager(home, v1, "v0.13.0", d.call)
	d.plist, d.domain = m.plist, m.domain
	t.Cleanup(func() { d.stop(syscall.SIGKILL) })
	save := func(path string) {
		must(t, os.MkdirAll(filepath.Dir(path), 0700))
		must(t, os.WriteFile(path, []byte("untouched"), 0600))
	}
	root := filepath.Join(home, "project & test")
	sentinels := []string{filepath.Join(home, "Library", "LaunchAgents", "other.plist"), filepath.Join(home, ".codex", "hooks.json"), filepath.Join(root, ".pyramid", "project.json"), filepath.Join(home, "Library", "Application Support", "orca", "other")}
	for _, s := range sentinels {
		save(s)
	}
	daemon := filepath.Join(v1, "monitord")
	b, err := isolated(home, daemon, "register", "-plain", "-root", root, "-metadata", ".pyramid").Output()
	must(t, err)
	id := strings.TrimSpace(string(b))
	args := []string{"-grant", id + "=" + root}
	dir := filepath.Join(home, ".pyramid-monitor")
	socket := filepath.Join(dir, "monitord.sock")
	registry := filepath.Join(dir, "registry.sqlite")
	index := filepath.Join(dir, id+".sqlite")
	permissions := func(path string, mode os.FileMode) {
		t.Helper()
		st, err := os.Lstat(path)
		must(t, err)
		if !owned(st) || st.Mode().Perm() != mode {
			t.Fatalf("unexpected %s permissions", filepath.Base(path))
		}
	}
	control := func(args ...string) {
		t.Helper()
		var out bytes.Buffer
		must(t, m.run(args, &out))
		if strings.Contains(out.String(), home) || strings.Contains(out.String(), id) {
			t.Fatal("sensitive diagnostic")
		}
		t.Log(strings.TrimSpace(out.String()))
	}
	control(append([]string{"install"}, args...)...)
	control("status")
	control("start")
	if d.starts != 1 {
		t.Fatal("duplicate start displaced service")
	}
	if err := m.run(append([]string{"install"}, args...), io.Discard); err == nil {
		t.Fatal("duplicate install")
	}
	for _, path := range []string{m.plist, registry, index, socket, filepath.Join(dir, "orca-v1.json"), filepath.Join(m.base, "service.json")} {
		permissions(path, 0600)
	}
	permissions(dir, 0700)
	permissions(m.base, 0700)
	before, err := os.Lstat(socket)
	must(t, err)
	duplicate := isolated(home, daemon, append([]string{"serve"}, args...)...)
	if err := duplicate.Run(); err == nil {
		t.Fatal("duplicate daemon")
	}
	after, err := os.Lstat(socket)
	must(t, err)
	if !os.SameFile(before, after) {
		t.Fatal("live socket replaced")
	}
	if err := isolated(home, filepath.Join(v1, "monitor"), "snapshot", "-worktree", strings.Repeat("0", 32)).Run(); err == nil {
		t.Fatal("unauthorized worktree")
	}
	watch := isolated(home, filepath.Join(v1, "monitor"), "watch", "-worktree", id)
	stdout, err := watch.StdoutPipe()
	must(t, err)
	must(t, watch.Start())
	watchStopped := false
	t.Cleanup(func() {
		if !watchStopped {
			watch.Process.Kill()
			watch.Wait()
		}
	})
	events := make(chan uint64, 4)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			var view struct {
				Metrics map[string]struct{ Value uint64 }
			}
			if json.Unmarshal(sc.Bytes(), &view) == nil {
				events <- view.Metrics["events"].Value
			}
		}
	}()
	want := func(n uint64) {
		t.Helper()
		select {
		case got := <-events:
			if got != n {
				t.Fatalf("pinned client saw %d events, want %d", got, n)
			}
		case <-time.After(14 * time.Second):
			t.Fatal("pinned client failed to reconnect")
		}
	}
	want(0)
	control("restart")
	d.stop(syscall.SIGKILL)
	if st, err := os.Lstat(socket); err != nil || st.Mode()&os.ModeSocket == 0 {
		t.Fatal("expected dead socket")
	}
	d.start() // Simulated KeepAlive after a crash.
	if !wait(6*time.Second, func() bool { return m.reachable(settings{Args: args}) }) {
		t.Fatal("stale socket recovery failed")
	}
	d.stop(syscall.SIGTERM)
	d.start() // Simulated logout/login with the same plist.
	if !wait(6*time.Second, func() bool { return m.reachable(settings{Args: args}) }) {
		t.Fatal("simulated login failed")
	}
	control("stop")
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatal("socket remained after stop")
	}
	if _, err := os.Lstat(m.plist); !os.IsNotExist(err) {
		t.Fatal("login job still present")
	}
	if err := isolated(home, daemon, "delete", "-worktree", id).Run(); err == nil {
		t.Fatal("active grant deleted")
	}

	addEvent(t, dir, root, id, "one")
	control("start")
	want(1)
	m.bundle, m.version = t.TempDir(), "v0.13.1"
	for _, name := range append(binaries, "SHA256SUMS") {
		data, err := os.ReadFile(filepath.Join(v2, name))
		must(t, err)
		if name == "monitor" {
			data[0] ^= 1
		}
		must(t, os.WriteFile(filepath.Join(m.bundle, name), data, 0700))
	}
	livePID := d.daemon.Process.Pid
	if err := m.run([]string{"update"}, io.Discard); !errors.Is(err, badRelease) || d.daemon.Process.Pid != livePID {
		t.Fatal("damaged release interrupted active service")
	}
	m.bundle = v2
	control("update")
	control("diagnose")
	control("stop")
	addEvent(t, dir, root, id, "two")
	control("start")
	want(2)
	control("rollback")
	if link, _ := os.Readlink(filepath.Join(m.base, "current")); link != "versions/v0.13.0" {
		t.Fatal("wrong rollback target")
	}
	d.failNext = true
	if err := m.run([]string{"update"}, io.Discard); err == nil || !strings.Contains(err.Error(), "restored") {
		t.Fatal("failed activation not rolled back", err)
	}
	control("status")

	// Interrupt after the version switch and before committing service.json.
	must(t, m.stop(settings{Args: args}))
	must(t, m.selectVersion("v0.13.1"))
	if err := m.run([]string{"status"}, io.Discard); err == nil {
		t.Fatal("missed interrupted upgrade")
	}
	control("recover")
	control("stop")
	// Rehearse an unsupported schema on the disposable grant. The live
	// file must retain the failed input until the owner repairs it.
	schema := func(query string) int {
		db, err := sql.Open("sqlite", index)
		must(t, err)
		defer db.Close()
		if query != "" {
			_, err = db.Exec(query)
			must(t, err)
		}
		var n int
		must(t, db.QueryRow("pragma user_version").Scan(&n))
		return n
	}
	if schema("PRAGMA user_version=99") != 99 {
		t.Fatal("fixture setup")
	}
	if err := m.run([]string{"start"}, io.Discard); err == nil || !strings.Contains(err.Error(), "rehearsal") {
		t.Fatal("unsupported schema accepted", err)
	}
	if d.daemon != nil || schema("") != 99 {
		t.Fatal("failed migration modified source")
	}
	schema("PRAGMA user_version=2")
	control("start")
	control("uninstall")
	must(t, watch.Process.Signal(syscall.SIGTERM))
	must(t, watch.Wait())
	watchStopped = true
	for _, s := range sentinels {
		if b, _ := os.ReadFile(s); string(b) != "untouched" {
			t.Fatal("altered unrelated data")
		}
	}
	for _, s := range []string{socket, m.plist, m.base} {
		if _, err := os.Lstat(s); !os.IsNotExist(err) {
			t.Fatal("install artifacts remained")
		}
	}
	for _, s := range []string{registry, index} {
		permissions(s, 0600)
	}
	db, err := store.Open(t.Context(), dir)
	must(t, err)
	r, err := db.Resume(t.Context(), id, root)
	must(t, err)
	view, err := r.Snapshot(t.Context())
	must(t, err)
	if view.Events != 2 {
		t.Fatal("lost history")
	}
	must(t, db.Close())
	must(t, isolated(home, daemon, "revoke", "-worktree", id).Run())
	must(t, isolated(home, daemon, "delete", "-worktree", id).Run())
	if _, err := os.Stat(index); !os.IsNotExist(err) {
		t.Fatal("revoked history retained after explicit delete")
	}
	t.Logf("%d real daemon starts, one at a time, 0 remaining. Pinned v1 events 0 → 1 → 2. SQLite and permissions preserved, unrelated files unchanged", d.starts)
}

func addEvent(t *testing.T, dir, root, id, seq string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, dir)
	must(t, err)
	defer db.Close()
	reg, err := db.Resume(ctx, id, root)
	must(t, err)
	cursor, err := reg.Position(ctx, "ci")
	must(t, err)
	body := fmt.Sprintf(`{"schema":"monitor-observation-v1","worktree_id":"%s","source":"ci","id":"%s","type":"ci.test","time":"2026-12-26T00:00:00Z","observed_at":"2026-12-26T00:00:00Z","provenance":{"adapter":"junit","basis":"published"},"freshness":"current","data":{"phase":"test"}}`, id, seq)
	result, err := reg.Commit(ctx, store.Batch{Source: "ci", Next: seq, After: cursor, Observations: []json.RawMessage{json.RawMessage(body)}})
	must(t, err)
	if result.Added != 1 {
		t.Fatal(result)
	}
}
