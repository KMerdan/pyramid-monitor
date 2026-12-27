package junit_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/junit"
	"github.com/KMerdan/pyramid-monitor/engine"
	"github.com/KMerdan/pyramid-monitor/engine/ci"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func scope() ci.Scope {
	t := time.Date(2026, 3, 8, 10, 0, 0, 0, time.UTC)
	return ci.Scope{Worktree: "project", Run: "run_private", Attempt: "attempt_private", At: t, ObservedAt: t.Add(time.Hour)}
}
func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func TestStrictAndRedacted(t *testing.T) {
	s := scope()
	raw := `<?xml version="1.0"?><testsuite tests="2" errors="1" name="private">
 <properties><property name="private" value="private"/></properties>
 <testcase name="private"><error>private</error></testcase><testcase name="ok"><system-out>private</system-out></testcase></testsuite>`
	rows, e := junit.Read(strings.NewReader(raw), s)
	must(t, e)
	out, e := json.Marshal(rows)
	must(t, e)
	if len(rows) != 2 || rows[0].Data.Outcome != "failed" || rows[1].Data.Outcome != "passed" || strings.Contains(string(out), "private") || strings.Contains(string(out), "pyramid") {
		t.Fatal("unexpected v1 projection")
	}
	for _, bad := range []string{
		"", raw + raw, raw + "!", `<testsuite tests="1"/>`, `<!DOCTYPE root><testsuite/>`, `<testcase name="a"/>`,
		`<testsuite><testcase name="a" name="b"/></testsuite>`, `<testsuite><testcase name="a"><error/><skipped/></testcase></testsuite>`,
		`<testsuite><testcase name="a"/><testcase name="a"/></testsuite>`,
		`<testsuite><testcase name="a"><flakyFailure/></testcase></testsuite>`, `<testsuite><testcase name="ok"/><private>`,
		strings.Repeat("<testsuite>", 25) + strings.Repeat("</testsuite>", 25),
		"<testsuite/>" + strings.Repeat(" ", junit.MaxBytes),
	} {
		if r, e := junit.Read(strings.NewReader(bad), s); e == nil || r != nil || strings.Contains(e.Error(), "private") {
			t.Fatal("accepted invalid document", len(bad))
		}
	}
	empty, e := junit.Read(strings.NewReader(`<testsuite tests="0"/>`), s)
	must(t, e)
	if len(empty) != 0 {
		t.Fatal(empty)
	}
}

func TestMembershipConflictAndClock(t *testing.T) {
	s := scope()
	h, e := ci.New(s.Worktree)
	must(t, e)
	data := []ci.Observation{s.Case([]string{"one"}, "passed"), s.Case([]string{"two"}, "failed")}
	must(t, h.Add(s, data))
	later := s
	later.ObservedAt = later.ObservedAt.Add(time.Minute)
	must(t, h.Add(later, []ci.Observation{later.Case([]string{"two"}, "failed"), later.Case([]string{"one"}, "passed")}))
	if !errors.Is(h.Add(s, data[:1]), ci.ErrConflict) {
		t.Fatal("partial replay")
	}
	foreign := s
	foreign.Worktree = "other"
	if !errors.Is(h.Add(foreign, nil), ci.ErrInvalid) {
		t.Fatal("foreign")
	}
	other := s
	other.Attempt = "second"
	if !errors.Is(h.Add(other, nil), ci.ErrConflict) {
		t.Fatal("ambiguous order")
	}
	other.At = other.At.Add(time.Minute)
	must(t, h.Add(other, nil))
	w := engine.Window{Start: "2026-03-08", End: "2026-03-09", Zone: time.UTC, AsOf: s.At}
	report, e := h.Analyze(w)
	must(t, e)
	if len(report.History) != 1 || report.Observations != 2 || report.Replays != 1 || report.Totals.Failed != 1 {
		t.Fatal(report)
	}
	w.AsOf = other.At
	report, e = h.Analyze(w)
	must(t, e)
	if len(report.History) != 2 || report.Totals.Tests != 0 || *report.History[1].FailureDelta != -1 {
		t.Fatal(report)
	}
}

func TestV1ContractAcrossTwoRegistrations(t *testing.T) {
	ctx := t.Context()
	temp := func() string {
		dir, e := filepath.EvalSymlinks(t.TempDir())
		must(t, e)
		must(t, os.Chmod(dir, 0700))
		return dir
	}
	db, e := store.Open(ctx, temp())
	must(t, e)
	defer db.Close()
	var ids []string
	for _, sample := range []string{"alpha", "beta"} {
		root := temp()
		must(t, os.Mkdir(filepath.Join(root, "artifacts"), 0700))
		reg, e := db.Register(ctx, store.Project{Root: root, Metadata: "artifacts", Plain: true})
		must(t, e)
		s := scope()
		s.Worktree = reg.ID()
		read := func(name string) []json.RawMessage {
			f, e := os.Open("../../testdata/junit/" + name + ".xml")
			must(t, e)
			defer f.Close()
			rows, e := junit.Read(f, s)
			must(t, e)
			var encoded []json.RawMessage
			for _, r := range rows {
				x, e := json.Marshal(r)
				must(t, e)
				encoded = append(encoded, x)
				if slices.Contains(ids, r.ID) {
					t.Fatal("reused identity")
				}
				ids = append(ids, r.ID)
			}
			return encoded
		}
		b := store.Batch{Source: "ci.junit", Next: "v1", Observations: read(sample)}
		got, e := reg.Commit(ctx, b)
		must(t, e)
		if got.Added != 3 {
			t.Fatal(got)
		}
		got, e = reg.Commit(ctx, b)
		must(t, e)
		if !got.Replayed {
			t.Fatal(got)
		}
		if sample == "alpha" {
			s.Attempt = "retry"
			s.At = s.At.Add(time.Minute)
			got, e = reg.Commit(ctx, store.Batch{Source: "ci.junit", After: "v1", Next: "v2", Observations: read("retry")})
			must(t, e)
			if got.Added != 3 {
				t.Fatal(got)
			}
		}
		hist, e := reg.History(ctx, 0, 10)
		must(t, e)
		count := map[string]int{"alpha": 6, "beta": 3}[sample]
		if len(hist) != count {
			t.Fatal(sample, len(hist))
		}
	}
}

func TestExplicitOutcomes(t *testing.T) {
	xml := `<testsuite tests="7" failures="2" errors="1" skipped="3">
		<testcase name="a" result="failed"/>
		<testcase name="b" result="skipped"/>
		<testcase name="c" status="run" result="completed"><failure/></testcase>
		<testcase name="d" status="notrun" result="suppressed"/>
		<testcase name="e" status="disabled" result="skipped"><skipped/></testcase>
		<testcase name="f" outcome="error"><error/></testcase>
		<testcase name="g" status="passed" result="passed"/>
	</testsuite>`
	rows, err := junit.Read(strings.NewReader(xml), scope())
	must(t, err)
	var outcomes []string
	for _, row := range rows {
		outcomes = append(outcomes, row.Data.Outcome)
	}
	want := []string{"failed", "skipped", "failed", "skipped", "skipped", "failed", "passed"}
	if !slices.Equal(outcomes, want) {
		t.Fatalf("got %v, want %v", outcomes, want)
	}
	for _, body := range []string{
		`status="passed"><failure/></testcase>`,
		`status="passed" result="failed"/>`,
		`result="passed"><error/></testcase>`,
		`result="failed"><skipped/></testcase>`,
		`result="skipped" outcome="passed"/>`,
		`result="private-unknown"/>`,
		`result=""/>`,
	} {
		raw := `<testsuite><testcase name="valid"/><testcase name="private" ` + body + `</testsuite>`
		rows, err := junit.Read(strings.NewReader(raw), scope())
		if !errors.Is(err, ci.ErrInvalid) || rows != nil || strings.Contains(err.Error(), "private") {
			t.Fatal("accepted contradictory result or exposed private input")
		}
	}
}

func TestXMLDeclaration(t *testing.T) {
	const suite = `<testsuite><testcase name="valid"/></testsuite>`
	for _, prefix := range []string{
		"",
		`<?xml version="1.0"?>`,
		`<?xml version='1.0' encoding='utf-8'?>`,
		`<?xml version="1.0" standalone="no"?>`,
		"<?xml version = '1.0'\nencoding = \"UTF-8\" standalone='yes' ?>\n",
	} {
		rows, err := junit.Read(strings.NewReader(prefix+suite), scope())
		must(t, err)
		if len(rows) != 1 {
			t.Fatal("lost valid report")
		}
	}
	for _, prefix := range []string{
		`<?xml?>`,
		`<?xml private?>`,
		`<?xml encoding='utf-8'?>`,
		`<?xml version='1.0' encoding='utf-16'?>`,
		`<?xml version='1.1'?>`,
		`<?xml version='1.0' encoding='utf-8' extra='private'?>`,
		`<?xml version='1.0' version='1.0'?>`,
		`<?xml version='1.0' standalone='yes' encoding='utf-8'?>`,
		`<?xml version='1.0' standalone='maybe'?>`,
		`<?xml version='1.0"?>`,
		`<?xml version='1.0'?><?xml version='1.0'?>`,
	} {
		rows, err := junit.Read(strings.NewReader(prefix+suite), scope())
		if !errors.Is(err, ci.ErrInvalid) || rows != nil || strings.Contains(err.Error(), "private") {
			t.Fatal("accepted invalid declaration or exposed private input")
		}
	}
}
