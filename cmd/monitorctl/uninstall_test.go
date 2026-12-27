package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cleanupFixture(t *testing.T) *manager {
	t.Helper()
	m := newManager(tempHome(t), "", "v0.13.0", func(args ...string) (string, error) {
		if args[0] != "print" {
			t.Fatal("unexpected supervisor operation")
		}
		return "", nil
	})
	lock, err := m.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	s := settings{Current: m.version, Previous: "v0.13.1", Enabled: true,
		Args: []string{"-grant", strings.Repeat("1", 32) + "=/approved"}}
	for _, version := range []string{s.Current, s.Previous} {
		dir := m.release(version)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		var manifest bytes.Buffer
		for _, name := range binaries {
			// Deliberately not executable. Removing a release needs only its checksums.
			data := []byte(version + " " + name)
			if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&manifest, "%x  %s\n", sha256.Sum256(data), name)
		}
		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), manifest.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.selectVersion(m.version); err != nil {
		t.Fatal(err)
	}
	if err := m.save(s); err != nil {
		t.Fatal(err)
	}
	if err := atomicFile(m.plist, m.agent(s.Args)); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestUninstallPreservesUnknownFiles(t *testing.T) {
	m := cleanupFixture(t)
	extras := []string{
		filepath.Join(m.release(m.version), ".DS_Store"),
		filepath.Join(m.base, "versions", ".stage-123", "monitor"),
		filepath.Join(m.release("v9.9.9"), "unrelated"),
		filepath.Join(m.base, ".monitor-456"),
		filepath.Join(m.base, ".select-789", "current"),
	}
	for _, path := range extras {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := m.run([]string{"uninstall"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "other installation files retained") || strings.Contains(out.String(), m.home) {
		t.Fatalf("missing or unsafe retention notice %q", out.String())
	}
	for _, path := range extras {
		if data, err := os.ReadFile(path); err != nil || string(data) != "preserve" {
			t.Fatal("unexpected file changed")
		}
	}
	for _, path := range []string{m.plist, filepath.Join(m.base, "service.json"), filepath.Join(m.base, "current"),
		m.release("v0.13.1"), filepath.Join(m.release(m.version), "monitord"), filepath.Join(m.release(m.version), "SHA256SUMS")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("managed artifact left behind")
		}
	}
}

func TestUninstallResumesAfterRemovingSomeBinaries(t *testing.T) {
	m := cleanupFixture(t)
	if err := os.Remove(filepath.Join(m.release(m.version), "monitor")); err != nil {
		t.Fatal(err)
	}
	if err := verify(m.release(m.version), m.version); !errors.Is(err, badRelease) {
		t.Fatal("accepted incomplete release for activation")
	}
	if err := m.run([]string{"uninstall"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(m.base); !os.IsNotExist(err) {
		t.Fatal("failed to finish uninstall")
	}
}

func TestUninstallChecksAllReleasesBeforeStopping(t *testing.T) {
	m := cleanupFixture(t)
	path := filepath.Join(m.release("v0.13.1"), "monitord")
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.run([]string{"uninstall"}, io.Discard); !errors.Is(err, badRelease) {
		t.Fatal("unexpected cleanup result", err)
	}
	for _, path := range []string{m.plist, filepath.Join(m.base, "current", "monitord"), path} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal("removed a file before completing validation")
		}
	}
}

func TestRefuseUnrelatedCurrentLink(t *testing.T) {
	m := cleanupFixture(t)
	path := filepath.Join(m.base, "current")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../other", path); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"recover", "uninstall"} {
		if err := m.run([]string{action}, io.Discard); !errors.Is(err, unsafePath) {
			t.Fatal("accepted an unrelated current link", err)
		}
		if link, err := os.Readlink(path); err != nil || link != "../other" {
			t.Fatal("modified an unrelated link")
		}
	}
}
