package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func args(path string) []string {
	return []string{"analyze", "-input", path, "-as-of", "2026-03-08T20:00:00Z", "-zone", "America/New_York", "-start", "2026-03-08", "-end", "2026-03-09"}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGoldenDay(t *testing.T) {
	input := fixture(t, "day.json")
	want := fixture(t, "day.expected.json")
	for _, path := range []string{"../../testdata/day.json", "-"} {
		var out bytes.Buffer
		err := run(args(path), bytes.NewReader(input), &out)
		if err != nil || !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("got %q, %v; want %q", out.Bytes(), err, want)
		}
	}
}

func TestErrorHasNoOutput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
		msg   string
	}{
		{"unknown command", []string{"launch"}, "usage:"},
		{"missing input", args("no-such-file"), "cannot open"},
		{"bad zone", append(args("-"), "-zone", "Local"), "-zone"},
		{"bad cutoff", append(args("-"), "-as-of", "now"), "-as-of"},
		{"conflicting replay", args("-"), "conflicting replay"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := run(tc.flags, bytes.NewReader(fixture(t, "conflict.json")), &out)
			if err == nil || !strings.Contains(err.Error(), tc.msg) || out.Len() != 0 {
				t.Fatalf("got %q, %v", out.Bytes(), err)
			}
		})
	}
}

func TestHelp(t *testing.T) {
	var out bytes.Buffer
	err := run([]string{"--help"}, nil, &out)
	if err != nil || !strings.Contains(out.String(), "monitor analyze") {
		t.Fatalf("got %q, %v", out.String(), err)
	}
}
