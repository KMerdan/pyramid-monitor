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

const correctReport = `{"schema":"monitor-weekly-report-v1","metrics":{
  "events":{"state":"known","value":1},
  "core_qa.attempts":{"state":"known","value":1},
  "core_qa.passed":{"state":"known","value":7},
  "core_qa.failed":{"state":"known","value":2},
  "core_qa.skipped":{"state":"known","value":1}}}`

// Both packages advertise the same protocol and valid manifests. Only
// the response to the offline replay distinguishes their capabilities.
func rollbackFixture(t *testing.T, enabled bool, previousReply string) (*manager, settings) {
	t.Helper()
	t.Setenv("MONITOR_TEST_PROFILE", "private")
	m := newManager(tempHome(t), "", "v0.13.1", func(args ...string) (string, error) {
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
	s := settings{Current: m.version, Previous: "v0.13.0", Enabled: enabled,
		Args: []string{"-grant", strings.Repeat("1", 32) + "=/approved"}}
	for version, reply := range map[string]string{s.Current: correctReport, s.Previous: previousReply} {
		dir := m.release(version)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		var manifest bytes.Buffer
		for _, name := range binaries {
			script := fmt.Sprintf(`#!/bin/sh
[ -z "$HOME$MONITOR_TEST_PROFILE" ] && [ "$PWD" = / ] || exit 1
if [ "$1" = --version ]; then echo '%s %s (protocol 1.0)'; exit 0; fi
[ "$1 $2 $3" = 'report -input -' ] || exit 1
while IFS= read -r line; do
  case "$line" in *pyramid.tests*) echo '%s'; exit 0;; esac
done
exit 1
`, name, version, reply)
			if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&manifest, "%x  %s\n", sha256.Sum256([]byte(script)), name)
		}
		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), manifest.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if m.selectVersion(s.Current) != nil || m.save(s) != nil || enabled && atomicFile(m.plist, m.agentFor(s)) != nil {
		t.Fatal("failed to prepare managed job")
	}
	return m, s
}

func TestRollbackRejectedBeforeTransition(t *testing.T) {
	tests := []struct {
		name    string
		enabled bool
		reply   string
	}{
		{"double counted", true, strings.Replace(correctReport, `"value":1`, `"value":2`, 1)},
		{"no QA metrics", false, `{"schema":"monitor-weekly-report-v1","metrics":{"events":{"state":"known","value":1}}}`},
		{"incorrect totals", false, strings.Replace(correctReport, `"value":7`, `"value":8`, 1)},
		{"partial", false, strings.ReplaceAll(correctReport, "known", "partial")},
		{"invalid", false, "not a report"},
		{"oversized", false, strings.Repeat(" ", 64<<10) + correctReport},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, s := rollbackFixture(t, tc.enabled, tc.reply)
			if !s.Enabled {
				var out bytes.Buffer
				if err := m.run([]string{"diagnose"}, &out); err != nil || !strings.Contains(out.String(), "rollback_available=false") {
					t.Fatalf("diagnose %q: %v", out.String(), err)
				}
			}
			m.launch = func(...string) (string, error) { t.Fatal("rollback reached launchd"); return "", nil }
			config := filepath.Join(m.base, "service.json")
			before, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.run([]string{"rollback"}, io.Discard); !errors.Is(err, incompatibleReader) {
				t.Fatal("wrong rollback result", err)
			}
			after, err := os.ReadFile(config)
			link, linkErr := os.Readlink(filepath.Join(m.base, "current"))
			present, plistErr := m.plistPresent(s)
			if err != nil || !bytes.Equal(before, after) || linkErr != nil || link != "versions/"+s.Current || plistErr != nil || present != s.Enabled {
				t.Fatal("blocked rollback changed the configuration, link or agent")
			}
		})
	}
}

func TestRollbackVerifiedWhileStopped(t *testing.T) {
	m, s := rollbackFixture(t, false, correctReport)
	if err := m.run([]string{"rollback"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := m.run([]string{"diagnose"}, &out); err != nil || !strings.Contains(out.String(), "version="+s.Previous+" protocol=1.0 enabled=false") ||
		!strings.Contains(out.String(), "rollback_available=true") {
		t.Fatalf("diagnose %q: %v", out.String(), err)
	}
	if err := os.Remove(filepath.Join(m.release(s.Current), "SHA256SUMS")); err != nil {
		t.Fatal(err)
	}
	m.launch = func(...string) (string, error) { t.Fatal("damaged release reached launchd"); return "", nil }
	if err := m.run([]string{"rollback"}, io.Discard); !errors.Is(err, badRelease) {
		t.Fatal("manifest must pass before probing compatibility", err)
	}
}
