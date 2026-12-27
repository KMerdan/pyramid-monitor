package usage

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	ledger "github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func root(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.Chmod(dir, 0700))
	return dir
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func counter(id string, in, out, cached, reason int64) codex.Record {
	r := codex.Record{Turn: digest("turn-private"), At: "2026-03-08T12:00:00.000Z",
		Input: in, Output: out, Total: in + out, CachedInput: cached, ReasoningOutput: reason}
	schema := "orca-codex-usage-v1"
	if id != "" {
		schema, r.Request, r.Origin = "orca-codex-request-v1", digest(id), digest("session-private")
	}
	r.ID = digest(schema + ":" + r.Turn + ":" + r.Request)
	return r
}

func checkMetric(t *testing.T, m Metric, state string, value int64, reason string) {
	t.Helper()
	if m.State != state || m.Reason != reason || (value < 0) != (m.Value == nil) || m.Value != nil && int64(*m.Value) != value {
		raw, _ := json.Marshal(m)
		t.Fatalf("got %s, want %s %d %s", raw, state, value, reason)
	}
}

var fixed = time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC)

func TestStoredV1AndPrivateProjection(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, root(t))
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	p := store.Project{Root: root(t), Plain: true, Metadata: ".project"}
	must(t, os.Mkdir(filepath.Join(p.Root, p.Metadata), 0700))
	reg, err := db.Register(ctx, p)
	must(t, err)
	first := counter("first", 80, 20, 40, 5)
	second := counter("second", 30, 10, 20, 1)
	turn := counter("", 110, 30, 60, 6)
	batch := store.Batch{Source: "codex", Next: "one"}
	var private []ledger.Evidence
	for _, r := range []codex.Record{first, first, second, turn} {
		b, err := r.Observation(reg.ID())
		must(t, err)
		batch.Observations = append(batch.Observations, b)
		e, err := Private(reg.ID(), r)
		must(t, err)
		private = append(private, e)
	}
	result, err := reg.Commit(ctx, batch)
	must(t, err)
	if result != (store.Result{Added: 3, Duplicates: 1}) {
		t.Fatal(result)
	}
	if replay, err := reg.Commit(ctx, batch); err != nil || !replay.Replayed {
		t.Fatal(replay, err)
	}
	verified, err := ledger.Analyze(ledger.Scope{WorktreeID: reg.ID(), AsOf: fixed}, private)
	must(t, err)
	if *verified.Total.CachedInput != 60 || *verified.Total.ReasoningOutput != 6 || *verified.Total.Measured != 140 || verified.Duplicates != 1 {
		t.Fatal(verified)
	}
	bad := first
	bad.CachedInput = 150
	if _, err := Private(reg.ID(), bad); err == nil {
		t.Fatal("invalid subset accepted")
	}

	// Start from a published v1 observation and use the real validator and
	// transaction for every row. A lifecycle event with the same subject and
	// timestamp still cannot confer a phase on a host request.
	sample, err := os.ReadFile("../../protocol/v1/examples/pyramid.jsonl")
	must(t, err)
	row := func(id, kind, basis, attempt, phase, counts string) json.RawMessage {
		return json.RawMessage(strings.NewReplacer(
			"wt_alpha", reg.ID(), "evt18", id, "pyramid.task.implemented", kind, "published", basis,
			`"evidence_id":"ref-1"`, `"attempt_id":"`+attempt+`","evidence_id":"`+first.Turn+`"`,
			`"phase":"execute","outcome":"implemented"`, `"phase":"`+phase+`"`+counts,
			"2026-12-27T00:00:0", "2026-03-08T12:00:0").Replace(string(sample)))
	}
	rows := []json.RawMessage{
		row("one", "pyramid.launch", "published", "A", "plan", ""),
		row("two", "pyramid.estimate", "estimated", "B", "execute", `,"input_tokens":90,"output_tokens":30`),
		row("three", "pyramid.document", "estimated", "B", "execute", `,"input_tokens":0,"output_tokens":25`),
		row("four", "pyramid.receipt", "published", "B", "execute", ""),
		row("five", "pyramid.task.implemented", "published", "C", "test", ""),
		row("six", "pyramid.estimate", "measured", "A", "plan", `,"input_tokens":999,"output_tokens":0`),
		row("seven", "codex.request", "measured", "A", "plan", `,"input_tokens":999,"output_tokens":0`),
		row("eight", "pyramid.daily", "estimated", "A", "plan", `,"input_tokens":999,"output_tokens":0`),
	}
	result, err = reg.Commit(ctx, store.Batch{Source: "pyramid.core", Next: "two", Observations: rows})
	must(t, err)
	if result != (store.Result{Added: len(rows)}) {
		t.Fatal(result)
	}
	history, err := reg.History(ctx, 0, store.MaxRows)
	must(t, err)
	var zero time.Time
	report, err := Analyze(reg.ID(), "PLAN-001", history, zero, zero, fixed)
	must(t, err)
	if report.Total.CachedInput != nil || report.Total.ReasoningOutput != nil || report.Total.Retries != nil || report.Total.Requests != 2 ||
		report.Total.Turns != 1 || report.Total.Freshness != "unknown" || len(report.ByRole) != 1 || len(report.Excluded) != 0 {
		t.Fatal(report)
	}
	metrics := Metrics(report)
	checkMetric(t, metrics["measured_tokens"], "partial", 140, "incomplete")
	checkMetric(t, metrics["measured_tokens.plan"], "known", 140, "")
	checkMetric(t, metrics["measured_tokens.execute"], "unavailable", -1, "no_evidence")
	checkMetric(t, metrics["estimated_tokens.execute"], "known", 120, "")
	checkMetric(t, metrics["estimated_tokens"], "known", 120, "")
	checkMetric(t, metrics["document_tokens"], "known", 25, "")
	checkMetric(t, metrics["requests"], "known", 2, "")
	checkMetric(t, metrics["turns"], "known", 1, "")
	checkMetric(t, metrics["retries"], "unavailable", -1, "incomplete")
	checkMetric(t, metrics["receipts"], "known", 1, "")
	blob, err := json.Marshal(report)
	must(t, err)
	for _, key := range []string{reg.ID(), first.ID, first.Turn, first.Origin, "PLAN-001", "TASK-201"} {
		if strings.Contains(string(blob), key) {
			t.Fatal("private key in report")
		}
	}
	again, err := Analyze(reg.ID(), "PLAN-001", history, zero, zero, fixed)
	must(t, err)
	if !reflect.DeepEqual(again, report) {
		t.Fatal("nondeterministic replay")
	}
	withoutLaunch, err := Analyze(reg.ID(), "PLAN-001", append(history[:3:3], history[4:]...), zero, zero, fixed)
	must(t, err)
	checkMetric(t, Metrics(withoutLaunch)["unassigned_tokens"], "known", 140, "")
	if withoutLaunch.ByPhase["plan"].Measured != nil || withoutLaunch.ByPhase["execute"].Measured != nil {
		t.Fatal("phase inferred from nearby activity")
	}
	t.Log("v1 SQLite replay measured 140 (plan 140), execute estimated 120, retained documents 25, receipts 1, request count 2, turn count 1, retries and subsets unavailable")
}

func TestZeroMissingConflictAndRejectedInput(t *testing.T) {
	r := counter("first", 0, 0, 0, 0)
	b, err := r.Observation("test")
	must(t, err)
	metrics := func(rows ...string) map[string]Metric {
		var records []store.Record
		for _, row := range rows {
			records = append(records, store.Record{Body: json.RawMessage(row)})
		}
		report, err := Analyze("test", "", records, time.Time{}, time.Time{}, fixed)
		must(t, err)
		return Metrics(report)
	}
	checkMetric(t, metrics()["measured_tokens"], "unavailable", -1, "no_evidence")
	checkMetric(t, metrics()["requests"], "unavailable", -1, "no_evidence")
	checkMetric(t, metrics(string(b))["measured_tokens"], "known", 0, "")
	checkMetric(t, metrics(strings.Replace(string(b), `"input_tokens":0,`, "", 1))["measured_tokens"], "unavailable", -1, "incomplete")
	checkMetric(t, metrics(string(b), strings.Replace(string(b), `"input_tokens":0`, `"input_tokens":1`, 1))["measured_tokens"], "unavailable", -1, "conflict")
	for _, raw := range []string{"{", `{"schema":"wrong"}`} {
		if _, err := Analyze("test", "", []store.Record{{Body: json.RawMessage(raw)}}, time.Time{}, time.Time{}, fixed); err == nil {
			t.Fatal("invalid history accepted")
		}
	}
}

func TestPartialUnassignedAndCoreRoleMetrics(t *testing.T) {
	first := ledger.Evidence{WorktreeID: "wt", Source: "codex", ID: "request", Kind: ledger.Request, At: fixed,
		Identity: ledger.Identity{TurnID: "first"}, Input: ledger.Known(80), Output: ledger.Known(20)}
	missing := first
	missing.ID, missing.TurnID, missing.Input = "missing", "second", ledger.Count{}
	before, err := Analyze("wt", "plan", nil, time.Time{}, time.Time{}, fixed, first, missing)
	must(t, err)
	checkMetric(t, Metrics(before)["unassigned_tokens"], "partial", 100, "incomplete")
	missingOnly, err := Analyze("wt", "plan", nil, time.Time{}, time.Time{}, fixed, missing)
	must(t, err)
	checkMetric(t, Metrics(missingOnly)["unassigned_tokens"], "unavailable", -1, "incomplete")
	audit := ledger.Evidence{WorktreeID: "wt", Source: "core", ID: "audit", At: fixed, Kind: ledger.Receipt,
		Identity: ledger.Identity{TurnID: "first", PlanID: "plan", Phase: "audit", Role: "check"}}
	review := ledger.Evidence{WorktreeID: "wt", Source: "core", ID: "review", At: fixed, Kind: ledger.Estimate, Tokens: ledger.Known(40),
		Identity: ledger.Identity{PlanID: "plan", Phase: "test", Role: "check"}}
	after, err := Analyze("wt", "plan", nil, time.Time{}, time.Time{}, fixed, first, audit, review)
	must(t, err)
	after.ByRole["client-controlled-name"] = after.Total
	m := Metrics(after)
	checkMetric(t, m["measured_tokens.audit"], "known", 100, "")
	checkMetric(t, m["estimated_tokens.test"], "known", 40, "")
	checkMetric(t, m["measured_tokens.role.check"], "partial", 100, "incomplete")
	checkMetric(t, m["estimated_tokens.role.check"], "known", 40, "")
	if len(m) != 27 {
		t.Fatal("unexpected metric names", m)
	}
	if _, ok := m["measured_tokens.role.client-controlled-name"]; ok {
		t.Fatal("unsafe metric name")
	}
}

func TestMeasuredAttributionReasons(t *testing.T) {
	host := func(id, turn, session string, input, output int64) ledger.Evidence {
		return ledger.Evidence{WorktreeID: "wt", Source: "codex", ID: id, Kind: ledger.Request, At: fixed,
			Identity: ledger.Identity{TurnID: turn, Session: session}, Input: ledger.Known(input), Output: ledger.Known(output)}
	}
	foreign := ledger.Evidence{WorktreeID: "wt", Source: "core", ID: "foreign", Kind: ledger.Launch, At: fixed,
		Identity: ledger.Identity{PlanID: "other", TurnID: "second", Attempt: "A", Phase: "test"}}
	r, err := Analyze("wt", "plan", nil, time.Time{}, time.Time{}, fixed,
		host("one", "first", "s1", 4, 1), host("two", "first", "s2", 7, 2),
		foreign, host("third", "second", "s2", 10, 1))
	must(t, err)
	r.Unassigned["private"] = r.Total
	m := Metrics(r)
	checkMetric(t, m["unassigned_tokens"], "partial", 25, "ambiguous")
	checkMetric(t, m["unassigned_tokens.shared_turn"], "partial", 14, "ambiguous")
	checkMetric(t, m["unassigned_tokens.foreign_plan"], "partial", 11, "ambiguous")
	if _, ok := m["unassigned_tokens.private"]; ok {
		t.Fatal("unrecognized reason escaped")
	}
	for _, value := range []int64{-1, 0, 1 << 53} {
		r.Unassigned["shared_turn"] = ledger.Summary{Measured: &value}
		delete(r.Unassigned, "foreign_plan")
		m = Metrics(r)
		if _, ok := m["unassigned_tokens.foreign_plan"]; ok {
			t.Fatal("absent measurement surfaced")
		}
		if value == 0 {
			checkMetric(t, m["unassigned_tokens.shared_turn"], "known", 0, "")
		} else if _, ok := m["unassigned_tokens.shared_turn"]; ok {
			t.Fatal("unsafe count surfaced")
		}
	}
}
