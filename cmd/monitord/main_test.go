package main

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStartupCheck(t *testing.T) {
	for _, tc := range []struct{ arg, message string }{
		{"check", "engine self-check passed"},
		{"--help", "usage: monitord check"},
	} {
		var out bytes.Buffer
		if err := run([]string{tc.arg}, &out); err != nil || !strings.Contains(out.String(), tc.message) {
			t.Fatalf("%s: got %q, %v", tc.arg, out.String(), err)
		}
	}
}

func TestNoImplicitGrant(t *testing.T) {
	for _, args := range [][]string{nil, {"serve"}, {"serve", "-root", "/arbitrary"}, {"serve", "-grant", "id=relative"}, {"register", "-root", "relative"}, {"check", "extra"}} {
		var out bytes.Buffer
		if err := run(args, &out); err == nil || out.Len() != 0 {
			t.Fatalf("%q: got %q, %v", args, out.String(), err)
		}
	}
}

// Request counts of all projects lie in one private directory. Naming it needs
// the runtime that filters them, and a project must not supply its own.
func TestActivityDirectoryNeedsApproval(t *testing.T) {
	home, root := testHome(t)
	var id bytes.Buffer
	if err := run([]string{"register", "-root", root, "-plain", "-metadata", ".pyramid"}, &id); err != nil {
		t.Fatal(err)
	}
	serve := []string{"serve", "-grant", strings.TrimSpace(id.String()) + "=" + root}
	runtime := []string{"-runtime", home + "/runtime", "-python", home + "/python", "-checkpoints", home + "/checkpoints"}
	for _, extra := range [][]string{
		{"-activity"},
		{"-activity", home + "/usage"},
		append(slices.Clone(runtime), "-activity", "usage"),
		append(slices.Clone(runtime), "-activity", root+"/usage"),
		append(slices.Clone(runtime), "-activity", home),
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		if err := live(ctx, append(slices.Clone(serve), extra...), io.Discard); err == nil || ctx.Err() != nil {
			t.Errorf("%q accepted: %v", extra, err)
		}
		cancel()
	}
}
