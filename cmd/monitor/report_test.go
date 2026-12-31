package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/internal/weekly"
)

const binding = "PRIVATE-WORKTREE"

func reportArgs(id string, extra ...string) []string {
	return append([]string{"report", "-worktree", id, "-as-of", "2026-03-09T05:00:00Z", "-zone", "America/New_York"}, extra...)
}

func output(t *testing.T, raw []byte, args []string) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := run(args, bytes.NewReader(raw), &out); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"PRIVATE", "CTX-", "1234567", "pyramid.core", "worktree_id", "cursor", "account"} {
		if strings.Contains(out.String(), marker) {
			t.Fatalf("leaked %s", marker)
		}
	}
	return out.Bytes()
}

func TestReportGoldenAndIndependentCounts(t *testing.T) {
	raw := fixture(t, "weekly/week.json")
	wantJSON := fixture(t, "weekly/week.expected.json")
	wantMD := fixture(t, "weekly/week.expected.md")
	file := reportArgs(binding, "-input", "../../testdata/weekly/week.json", "-start", "2026-03-02", "-end", "2026-03-09")
	if b := output(t, nil, file); !bytes.Equal(b, wantJSON) {
		t.Fatal("JSON replay changed")
	}
	if b := output(t, raw, reportArgs(binding, "-input", "-", "-format", "markdown")); !bytes.Equal(b, wantMD) {
		t.Fatal("Markdown replay changed")
	}
	b := output(t, raw, reportArgs(binding, "-input", "-", "-format", "both"))
	var view struct {
		Schema            string
		Start             string `json:"start_utc"`
		End               string `json:"end_utc"`
		Git               string `json:"observed_git_head"`
		Observed          string `json:"status_observed_at"`
		Empty, Incomplete bool
		Metrics           map[string]service.Metric
		Markdown          string
	}
	if err := json.Unmarshal(b, &view); err != nil {
		t.Fatal(err)
	}
	if view.Schema != "monitor-weekly-report-v1" || view.Empty || view.Incomplete || view.Start != "2026-03-02T05:00:00Z" ||
		view.End != "2026-03-09T04:00:00Z" || view.Observed != "2026-03-09T04:05:00Z" || view.Git != "000abc012def" ||
		view.Markdown != string(wantMD) {
		t.Fatal("unexpected calendar, status or paired output")
	}
	var schema struct {
		Properties struct {
			Metrics struct {
				Required      []string
				MaxProperties int
			}
		}
	}
	if err := json.Unmarshal(fixture(t, "../engine/weekly/result.schema.json"), &schema); err != nil {
		t.Fatal(err)
	}
	contract := schema.Properties.Metrics
	// A CI-only capture keeps the old fixed projection. Two optional
	// groups add four Core and five independent report metrics.
	if len(view.Metrics) != len(contract.Required) || len(contract.Required)+9 != contract.MaxProperties {
		t.Fatal("unexpected metric count")
	}
	for _, key := range contract.Required {
		if _, ok := view.Metrics[key]; !ok {
			t.Errorf("missing %s", key)
		}
	}
	// 23 rows less 2 duplicate IDs, 1 before and 1 at the exclusive end.
	// Two plans both use A. A in the current plan submitted twice.
	// QA tried two cases twice. The final turn reconciles 100 + 40.
	for name, want := range map[string]uint64{
		"events": 19, "history.before_start": 1, "history.outside_current": 1, "history.missing_versions": 0,
		"activity.tasks": 3, "activity.delivered": 2, "activity.submissions": 3, "activity.blocked": 1,
		"activity.reopened": 1, "activity.reworked": 1, "activity.replans": 1, "activity.restores": 1,
		"audit.passed": 1, "audit.failed": 1, "audit.pending": 1, "qa.attempts": 2, "qa.passed": 2, "qa.failed": 1, "qa.skipped": 1,
		"current.implemented": 1, "current.verified": 0, "current.blocked": 1, "current.criteria_bp": 7500, "current.plan_revision": 2,
		"usage.requests": 2, "usage.turns": 1, "usage.measured_tokens": 140, "usage.estimated_tokens": 120,
		"usage.measured_tokens.test": 140, "usage.measured_tokens.role.check": 140, "usage.estimated_tokens.test": 120, "usage.estimated_tokens.role.check": 120,
	} {
		got := view.Metrics[name]
		if got.State != "known" || got.Value == nil || *got.Value != want {
			t.Errorf("%s want known %d, got %+v", name, want, got)
		}
	}
	for _, key := range []string{"current.coverage_bp", "current.proof", "current.released", "usage.retries", "usage.measured_tokens.execute"} {
		if q := view.Metrics[key]; q.State != "unavailable" || q.Value != nil || q.Reason == "" {
			t.Errorf("unsupported %s got %+v", key, q)
		}
	}
	t.Log("19 events, 3 distinct tasks, 2 delivered, 3 submissions, 2 QA attempts, 140 measured and 120 estimated")
}

func TestReportCalendarDefaultsAndBadArguments(t *testing.T) {
	for _, tc := range []struct{ clock, start, end string }{
		{"2026-03-09T03:59:59Z", "2026-02-23", "2026-03-02"},
		{"2026-03-09T04:00:00Z", "2026-03-02", "2026-03-09"},
		{"2026-11-02T05:00:00Z", "2026-10-26", "2026-11-02"},
	} {
		at, _ := time.Parse(time.RFC3339, tc.clock)
		w, ok := dates(service.Window{TimeZone: "America/New_York"}, at)
		if !ok || w.Start != tc.start || w.End != tc.end {
			t.Fatalf("%s got %+v", tc.clock, w)
		}
	}
	for _, args := range [][]string{
		{"report"}, reportArgs(""), reportArgs("wrong"), reportArgs(binding, "-worktree", binding),
		reportArgs(binding, "-format", "html"), reportArgs(binding, "-zone", "Local"), reportArgs(binding, "-zone", "bad"),
		reportArgs(binding, "-as-of", "2026-03-09T05:00:00+00:00"), reportArgs(binding, "-end", "2026-03-05"),
		reportArgs(binding, "-start", "2026-03-01", "-end", "2026-03-01"), reportArgs(binding, "-start", "2026-02-31"),
	} {
		var out bytes.Buffer
		err := run(append(args, "-input", "-"), bytes.NewReader(fixture(t, "weekly/week.json")), &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatalf("unsafe response %v", args)
		}
	}
}

// The private side information is fixed as it would be in one live poll.
// All occurrence records cross the real registration and SQLite boundary.
type reportFixture struct {
	service.Source
	pub weekly.Publication
}

func (f reportFixture) Report(ctx context.Context, r *store.Registration, at time.Time, w service.Window) (service.Snapshot, error) {
	p, err := weekly.Read(ctx, r, f.pub.Cursor)
	if err != nil {
		return service.Snapshot{}, err
	}
	p.Current, p.Active, p.Freshness, p.Roles = f.pub.Current, f.pub.Active, f.pub.Freshness, f.pub.Roles
	return p.Analyze(ctx, at, w)
}

func TestReportEquivalentOverUnixSocket(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tmp, err := os.MkdirTemp("/tmp", "week-")
	must(err)
	defer os.RemoveAll(tmp)
	home, err := filepath.EvalSymlinks(tmp)
	must(err)
	t.Setenv("HOME", home)
	root := filepath.Join(home, "project")
	must(os.MkdirAll(filepath.Join(root, "meta"), 0700))
	dir, err := service.Prepare(home)
	must(err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db, err := store.Open(ctx, dir)
	must(err)
	defer db.Close()
	reg, err := db.Register(ctx, store.Project{Root: root, Plain: true, Metadata: "meta"})
	must(err)
	raw := bytes.ReplaceAll(fixture(t, "weekly/week.json"), []byte(binding), []byte(reg.ID()))
	pub, err := weekly.Decode(bytes.NewReader(raw), reg.ID())
	must(err)
	batches := map[string][]json.RawMessage{}
	for _, row := range pub.Rows {
		var o struct{ Source string }
		must(json.Unmarshal(row.Body, &o))
		batches[o.Source] = append(batches[o.Source], row.Body)
	}
	before, err := reg.Snapshot(ctx)
	must(err)
	for src, rows := range batches {
		_, err := reg.CommitClean(ctx, store.Batch{Source: src, Next: "loaded", Observations: rows})
		must(err)
	}
	if _, err := weekly.Read(ctx, reg, before.Cursor); err != store.ErrCursor {
		t.Fatal("read across two publications")
	}
	snap, err := reg.Snapshot(ctx)
	must(err)
	pub.Cursor = snap.Cursor
	server := service.New(home, db, reportFixture{pub: pub})
	must(server.Register(ctx, reg))
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	defer func() { cancel(); must(<-done) }()
	end := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "orca-v1.json")); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("service not ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
	client := output(t, nil, reportArgs(reg.ID(), "-format", "both"))
	offline := output(t, raw, reportArgs(reg.ID(), "-input", "-", "-format", "both"))
	if !bytes.Equal(client, offline) || bytes.Contains(client, []byte(reg.ID())) {
		t.Fatal("CLI differs from stored service projection or leaked the scope")
	}
	at, _ := time.Parse(time.RFC3339, "2026-03-09T05:00:00Z")
	wire, err := service.RequestReport(ctx, home, reg.ID(), at, service.Window{Start: "2026-03-02", End: "2026-03-09", TimeZone: "America/New_York"})
	must(err)
	var expected struct{ Metrics map[string]service.Metric }
	must(json.Unmarshal(fixture(t, "weekly/week.expected.json"), &expected))
	if !reflect.DeepEqual(wire.Metrics, expected.Metrics) {
		t.Fatal("wire metrics differ from JSON")
	}
	t.Logf("identical JSON and Markdown, %d service metrics, 0 differences", len(wire.Metrics))
	must(server.Revoke(ctx, reg.ID()))
	var out bytes.Buffer
	if err := run(reportArgs(reg.ID()), nil, &out); err == nil || out.Len() != 0 {
		t.Fatal("served a revoked project")
	}
}
