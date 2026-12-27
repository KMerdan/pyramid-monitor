package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func TestPreflightOnlySelectedGrant(t *testing.T) {
	home, root := testHome(t)
	var id bytes.Buffer
	if err := live(t.Context(), []string{"register", "-root", root, "-plain", "-metadata", ".pyramid"}, &id); err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(id.String())
	dir := filepath.Join(home, ".pyramid-monitor")
	path := filepath.Join(dir, key+".sqlite")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(dir, strings.Repeat("a", 32)+".sqlite")); err != nil {
		t.Fatal(err)
	}
	args := []string{"preflight", "-grant", key + "=" + root}
	if err := live(t.Context(), args, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("migration rehearsal changed original database")
	}
	active, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := live(t.Context(), args, &bytes.Buffer{}); err == nil {
		t.Fatal("preflight bypassed live lock")
	}
	if err := active.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := live(ctx, args, &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
