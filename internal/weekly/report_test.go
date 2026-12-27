package weekly

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/service"
)

const project = "PRIVATE-WORKTREE"
const empty = `{"schema":"monitor-weekly-input-v1","worktree_id":"PRIVATE-WORKTREE","observations":[]}`

var window = service.Window{Start: "2026-03-02", End: "2026-03-09", TimeZone: "America/New_York"}
var cutoff = time.Date(2026, 3, 9, 5, 0, 0, 0, time.UTC)

func input(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/weekly/week.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func load(t *testing.T, raw string) Publication {
	t.Helper()
	p, err := Decode(strings.NewReader(raw), project)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func analyze(t *testing.T, p Publication, at time.Time, w service.Window) service.Snapshot {
	t.Helper()
	s, err := p.Analyze(t.Context(), at, w)
	if err != nil || !s.Valid() {
		t.Fatalf("invalid snapshot %v", err)
	}
	return s
}

func expect(t *testing.T, s service.Snapshot, name string, n uint64) {
	t.Helper()
	q := s.Metrics[name]
	if q.State != "known" || q.Value == nil || *q.Value != n {
		t.Errorf("wrong %s, wanted %d got %+v", name, n, q)
	}
}

func unavailable(t *testing.T, s service.Snapshot, names ...string) {
	t.Helper()
	for _, name := range names {
		q := s.Metrics[name]
		if q.State != "unavailable" || q.Value != nil || q.Reason == "" {
			t.Errorf("expected %s unavailable, got %+v", name, q)
		}
	}
}

func TestRejectInvalidScopeAndReplay(t *testing.T) {
	raw := input(t)
	edit := func(a, b string) string {
		if !strings.Contains(raw, a) {
			t.Fatal("invalid test mutation")
		}
		return strings.Replace(raw, a, b, 1)
	}
	for name, s := range map[string]string{
		"invalid": "{", "non-object": "[]", "trailing": raw + empty, "case": edit("worktree_id", "Worktree_ID"),
		"missing":     strings.Replace(empty, `,"observations":[]`, "", 1),
		"unknown":     edit(`"current": {`, `"extra":"PRIVATE", "current": {`),
		"null":        edit(`"blocked": 1`, `"blocked": null`),
		"duplicate":   edit(`"schema":`, `"worktree_id":"other","schema":`),
		"foreign-row": edit(`"worktree_id":"PRIVATE-WORKTREE"`, `"worktree_id":"other"`),
		"foreign-current": edit(`"current": {
    "worktree_id": "PRIVATE-WORKTREE"`, `"current": {"worktree_id":"other"`),
		"conflict":     edit(`"subject":"PRIVATE-A"`, `"subject":"other"`),
		"invalid-role": edit(`"check"`, `"PRIVATE"`), "unknown-join": edit(`"PRIVATE-launch":`, `"other":`),
		"invalid-count": edit(`"primary": 5`, `"primary": 2`),
		"empty-head":    edit(`"git_head": "000abc012def1234567123456712345671234567"`, `"git_head": ""`),
		"invalid-head":  edit("000abc012def", "PRIVATE"),
		"unbound-event": edit("PRIVATE-core5", "other"), "duplicate-active": edit("PRIVATE-core5", "PRIVATE-core4"),
		"foreign-head": edit("CTX-0000000000000000000000000000000B", "CTX-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"),
		"bad-row":      edit(`"phase":"plan"`, `"phase":"plan","prompt":"PRIVATE"`),
	} {
		t.Run(name, func(t *testing.T) {
			p, err := Decode(strings.NewReader(s), project)
			if err == nil {
				_, err = p.Analyze(t.Context(), cutoff, window)
			}
			if err != ErrInput {
				t.Fatalf("expected fixed error, got %v", err)
			}
		})
	}
}

func TestCoverageAndCurrentCutoff(t *testing.T) {
	p := load(t, input(t))
	if len(p.Rows) != 21 {
		t.Fatal("expected 21 distinct observations")
	}
	s := analyze(t, p, cutoff.Add(-time.Hour), window)
	expect(t, s, "events", 19)
	expect(t, s, "window.incomplete", 1)
	if q := s.Metrics["usage.measured_tokens"]; q.State != "partial" || q.Value == nil || *q.Value != 140 {
		t.Fatal("lost host subtotal without a trusted plan")
	}
	unavailable(t, s, "current.blocked", "current.git_head_48", "current.proof", "history.outside_current", "usage.measured_tokens.role.check")
	if s.Freshness != "unknown" {
		t.Fatal("revealed a future status")
	}
	s = analyze(t, p, cutoff.Add(-2*time.Hour), window)
	expect(t, s, "window.cut_short", 1)
	expect(t, s, "activity.restores", 0)
	expect(t, s, "events", 18)

	p.Freshness = "stale"
	s = analyze(t, p, cutoff, window)
	expect(t, s, "window.incomplete", 1)
	unavailable(t, s, "current.git_head_48", "current.proof")
	p.Freshness = "current"
	p.Active = p.Active[1:]
	s = analyze(t, p, cutoff, window)
	expect(t, s, "history.missing_versions", 1)
	expect(t, s, "window.incomplete", 1)
	expect(t, s, "current.blocked", 1)
	if q := s.Metrics["activity.submissions"]; q.State != "partial" || q.Value == nil || *q.Value != 3 {
		t.Fatal("gap concealed")
	}
	p.Rejected, p.MeterIssues = 2, true
	s = analyze(t, p, cutoff, window)
	expect(t, s, "history.rejected", 2)
	if s.Metrics["usage.measured_tokens"].State != "partial" || s.Metrics["qa.attempts"].State != "partial" {
		t.Fatal("unqualified subtotal")
	}
}

func TestQuietHistoryAndLateBaseline(t *testing.T) {
	s := analyze(t, load(t, empty), cutoff, window)
	expect(t, s, "events", 0)
	expect(t, s, "window.empty", 1)
	expect(t, s, "window.incomplete", 1)
	expect(t, s, "history.starts_late", 1)
	unavailable(t, s, "activity.delivered", "qa.passed", "current.implemented", "usage.measured_tokens")
	var out bytes.Buffer
	if err := Write(&out, "markdown", window, s); err != nil || !strings.Contains(out.String(), "Empty interval") || !strings.Contains(out.String(), "Incomplete interval") {
		t.Fatal("empty interval not marked")
	}

	p := load(t, input(t))
	quiet := service.Window{Start: "2026-03-16", End: "2026-03-23", TimeZone: "America/New_York"}
	at := cutoff.AddDate(0, 0, 14)
	p.Current.At = at
	s = analyze(t, p, at, quiet)
	expect(t, s, "events", 0)
	expect(t, s, "window.empty", 1)
	expect(t, s, "window.incomplete", 0)
	expect(t, s, "history.before_start", 21)
	expect(t, s, "activity.delivered", 0)
	expect(t, s, "current.blocked", 1)
	unavailable(t, s, "usage.measured_tokens")

	before := service.Window{Start: "2026-02-23", End: "2026-03-02", TimeZone: "America/New_York"}
	s = analyze(t, p, at, before)
	expect(t, s, "events", 1)
	expect(t, s, "history.starts_late", 1)
	expect(t, s, "window.incomplete", 1)
}

func TestFixedProjectionAndLimits(t *testing.T) {
	p := load(t, input(t))
	s := analyze(t, p, cutoff, window)
	s.Cursor = "PRIVATE-CURSOR"
	s.Metrics["PRIVATE.UNEXPECTED"] = known(1)
	var out bytes.Buffer
	if err := Write(&out, "both", window, s); err != nil || strings.Contains(out.String(), "PRIVATE") {
		t.Fatal("unsafe rendering")
	}
	delete(s.Metrics, "events")
	if err := Write(&out, "json", window, s); err != ErrReport {
		t.Fatal("accepted older peer response")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Analyze(ctx, cutoff, window); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	for len(p.Rows) <= maxEvents {
		p.Rows = append(p.Rows, p.Rows...)
	}
	if _, err := p.Analyze(t.Context(), cutoff, window); err != ErrLimit {
		t.Fatal("unbounded history")
	}
}
