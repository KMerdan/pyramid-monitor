package main

import (
	"bytes"
	"strings"
	"testing"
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
