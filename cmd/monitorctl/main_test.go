package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tempHome(t *testing.T) string {
	t.Helper()
	tmp, err := os.MkdirTemp("/tmp", "m13-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	home, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func TestExplicitOnly(t *testing.T) {
	grant := strings.Repeat("1", 32) + "=/some & path"
	allowed := []string{"-grant", grant, "-runtime", "/runtime", "-python", "/python", "-checkpoints", "/state", "-receipts", "-codex-home", "/account", "-activity", "/usage"}
	if !validArgs(allowed) {
		t.Fatal("documented options rejected")
	}
	for _, args := range [][]string{nil, {"-grant", "bad"}, {"-grant", grant, "-grant", grant}, {"-grant", grant, "-revoke-on-hup"}, {"-grant", grant, "-receipts"},
		{"-grant", grant, "-activity", "/usage"}, append(allowed, "-activity", "/again"), {"-grant", grant, "-activity", "relative", "-runtime", "/runtime", "-python", "/python", "-checkpoints", "/state"},
		{"-grant", grant, "-runtime", "relative"}, {"-grant", grant + "\nnew"}} {
		if validArgs(args) {
			t.Fatal("accepted invalid opt-in")
		}
	}
	m := newManager(tempHome(t), "", "dev", func(...string) (string, error) { t.Fatal("unexpected supervisor call"); return "", nil })
	if err := m.run([]string{"install"}, io.Discard); err == nil {
		t.Fatal("implicit install")
	}
	if _, err := os.Stat(m.base); !os.IsNotExist(err) {
		t.Fatal("wrote before opt in")
	}
	var out bytes.Buffer
	if run([]string{"--version"}, &out) != nil || !strings.Contains(out.String(), "protocol 1.0") {
		t.Fatal(out.String())
	}
}

func TestRejectRedirectAndUnmanagedJob(t *testing.T) {
	m := newManager(tempHome(t), "", "dev", func(args ...string) (string, error) {
		if args[0] != "print" {
			t.Fatal("changed unmanaged job")
		}
		return "path = /other.plist", nil
	})
	if err := m.stop(settings{}); err == nil {
		t.Fatal("accepted foreign job")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(m.home, "Library")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.lock(); !errors.Is(err, unsafePath) {
		t.Fatal("followed library link", err)
	}
}

func TestSerialOperationsAndOwnedPlist(t *testing.T) {
	m := newManager(tempHome(t), "", "dev", func(...string) (string, error) { return "", nil })
	lock, err := m.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if another, err := m.lock(); err == nil {
		another.Close()
		t.Fatal("competing installer admitted")
	}
	if err := os.WriteFile(m.plist, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.stop(settings{}); err == nil {
		t.Fatal("ignored unexpected plist")
	}
	if b, err := os.ReadFile(m.plist); err != nil || string(b) != "unrelated" {
		t.Fatal("altered unrelated file")
	}
}

func TestHistorySourcesAreExplicitAndRepeatable(t *testing.T) {
	grant := strings.Repeat("1", 32) + "=/checkout"
	args := []string{"-grant", grant, "-codex-sessions", "/one", "-codex-sessions", "/two", "-claude-projects", "/three", "-opencode-db", "/four.db"}
	if !validArgs(args) {
		t.Fatal("distinct roots rejected")
	}
	for _, path := range []string{"relative", "/one", "/one/../two"} {
		if validArgs(append(args, "-codex-sessions", path)) {
			t.Fatal("invalid path accepted")
		}
	}
}

func TestLiveAgentTransition(t *testing.T) {
	m := newManager(tempHome(t), "", "v0.14.0", nil)
	lock, err := m.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	grant := []string{"-grant", strings.Repeat("a", 32) + "=/checkout"}
	live := settings{Current: m.version, Args: append(grant, "-runtime", "/runtime", "-python", "/python", "-checkpoints", "/checkpoints")}
	prior := live
	prior.Current = "v0.13.0"
	standard, background := m.agentFor(live), m.agentFor(prior)
	if bytes.Equal(background, standard) || !bytes.Equal(standard, bytes.Replace(background, []byte("<string>Background</string>"), []byte("<string>Standard</string>"), 1)) {
		t.Fatal("unexpected change to managed launch agent")
	}
	check := func(s settings, data []byte, want bool) {
		t.Helper()
		if err := atomicFile(m.plist, data); err != nil {
			t.Fatal(err)
		}
		if ok, err := m.plistPresent(s); ok != want || (err == nil) != want {
			t.Fatalf("managed agent: %t, %v", ok, err)
		}
	}
	check(prior, background, true)
	check(prior, standard, true)
	check(live, standard, true)
	check(live, bytes.Replace(standard, []byte("/checkout"), []byte("/other"), 1), false)
	check(live, bytes.Replace(standard, []byte("Standard</string>"), []byte("Interactive</string>"), 1), false)
	history := settings{Current: m.version, Args: grant}
	check(history, m.agentFor(history), true)
	check(history, m.agentBytes(grant, true), false)
}
