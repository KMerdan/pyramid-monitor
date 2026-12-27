package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIReplayAndMalformedInput(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", "/unavailable")
	bad := filepath.Join(t.TempDir(), "private-file.xml")
	if e := os.WriteFile(bad, []byte(`<testsuite><testcase name="private"/><invalid`), 0600); e != nil {
		t.Fatal(e)
	}
	for _, project := range []string{"alpha", "beta"} {
		args := []string{project, "2026-01-01T13:00:00Z"}
		one := []string{"run_private", "first", "2026-01-01T10:00:00Z", "../../testdata/junit/" + project + ".xml"}
		args = append(args, one...)
		if project == "alpha" {
			args = append(args, one...)
			args = append(args, "run_private", "second", "2026-01-01T11:00:00Z", "../../testdata/junit/retry.xml",
				"run_private", "third", "2026-01-01T12:00:00Z", bad)
		}
		var b bytes.Buffer
		err := run(args, &b)
		if (err != nil) != (project == "alpha") || strings.Contains(b.String(), "private") || strings.Contains(b.String(), "case-") {
			t.Fatal(err, b.String())
		}
		var report output
		if e := json.Unmarshal(b.Bytes(), &report); e != nil {
			t.Fatal(e)
		}
		r := report.Report
		if r.Worktree != project || r.Totals.Tests != 3 || len(r.Unavailable) != 4 {
			t.Fatal(r)
		}
		if project == "alpha" {
			if len(report.Diagnostics) != 1 || report.Diagnostics[0].Index != 4 || report.Diagnostics[0].Worktree != "alpha" ||
				r.Observations != 6 || r.Totals.Passed != 2 || r.Totals.Failed != 0 || r.Totals.Skipped != 1 || r.Replays != 1 ||
				len(r.History) != 2 || r.History[0].Failed != 1 || *r.History[1].FailureDelta != -1 {
				t.Fatal(report)
			}
		} else if len(r.History) != 1 || r.Observations != 3 || r.Totals.Passed != 3 || r.Totals.Failed != 0 {
			t.Fatal(report)
		}
	}
}

func TestRejectedRetryPreservesPriorReport(t *testing.T) {
	for _, bad := range []string{
		`<?xml broken?><testsuite><testcase name="private"/></testsuite>`,
		`<testsuite><testcase name="private" result="unrecognized"/></testsuite>`,
		`<testsuite><testcase name="private" status="passed" result="failed"/></testsuite>`,
		`<testsuite><testcase name="private" status="passed"><failure/></testcase></testsuite>`,
	} {
		path := filepath.Join(t.TempDir(), "private.xml")
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"alpha", "2026-01-01T13:00:00Z",
			"run", "one", "2026-01-01T10:00:00Z", "../../testdata/junit/alpha.xml",
			"run", "two", "2026-01-01T11:00:00Z", path}
		var b bytes.Buffer
		if err := run(args, &b); err == nil || strings.Contains(b.String(), "private") {
			t.Fatal("retry accepted or leaked fixture data")
		}
		var out output
		if err := json.Unmarshal(b.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Diagnostics) != 1 || out.Diagnostics[0].Worktree != "alpha" || out.Diagnostics[0].Index != 2 || out.Diagnostics[0].Code == "" {
			t.Fatal("missing scoped diagnostic")
		}
		r := out.Report
		if r == nil || len(r.History) != 1 || r.Observations != 3 || r.Replays != 0 || r.Totals.Tests != 3 ||
			r.Totals.Failed != 1 || r.Totals.Passed != 1 || r.Totals.Skipped != 1 {
			t.Fatal("rejected retry changed prior results")
		}
	}
}
