package usage

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var instant = time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC)
var all = Scope{WorktreeID: "private-tree", PlanID: "private-plan", AsOf: instant.AddDate(0, 0, 2)}

func host(id, turn, session string, in, out int64) Evidence {
	return Evidence{WorktreeID: all.WorktreeID, Source: "codex", ID: id, At: instant, Freshness: "current",
		Kind: Request, Identity: Identity{TurnID: turn, Session: session}, Input: Known(in), Output: Known(out)}
}

func workflow(kind Kind, id, attempt, task, phase, role string) Evidence {
	return Evidence{WorktreeID: all.WorktreeID, Source: "pyramid.usage", ID: id, Kind: kind, At: instant, Freshness: "current",
		Identity: Identity{PlanID: all.PlanID, Attempt: attempt, Task: task, Phase: phase, Role: role}}
}

func run(t *testing.T, scope Scope, rows ...Evidence) Report {
	t.Helper()
	r, err := Analyze(scope, rows)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func want(t *testing.T, n *int64, v int64) {
	t.Helper()
	if n == nil {
		t.Fatalf("missing quantity, want %d", v)
	}
	if *n != v {
		t.Fatalf("got %d, want %d", *n, v)
	}
}

func TestRequestDeltasTurnCheckAndRetry(t *testing.T) {
	launch := workflow(Launch, "link", "A", "T1", "plan", "executor")
	launch.TurnID = "one"
	first := host("response-1", "one", "s1", 80, 20)
	first.CachedInput, first.ReasoningOutput, first.Number = Known(40), Known(5), 1
	replay := first
	replay.ObservedAt, replay.Freshness = instant.Add(time.Minute), "stale"
	retry := host("response-2", "one", "s1", 30, 10)
	retry.CachedInput, retry.ReasoningOutput, retry.Number = Known(20), Known(1), 2
	total := host("total", "one", "", 110, 30)
	total.Kind, total.CachedInput, total.ReasoningOutput = Turn, Known(60), Known(6)
	estimate := workflow(Estimate, "text", "A", "T1", "plan", "")
	estimate.Tokens = Known(120)
	rows := []Evidence{launch, first, replay, retry, total, estimate}
	report := run(t, all, rows...)
	s := report.Total
	want(t, s.Measured, 140)
	want(t, s.Estimated, 120)
	want(t, s.Input, 110)
	want(t, s.Output, 30)
	want(t, s.CachedInput, 60)
	want(t, s.ReasoningOutput, 6)
	want(t, s.Retries, 1)
	want(t, report.ByPhase["plan"].Measured, 140)
	want(t, report.ByRole["executor"].Estimated, 120)
	if s.Requests != 2 || s.Turns != 1 || s.Tasks != 1 || s.Attempts != 1 || report.Duplicates != 1 ||
		s.Freshness != "stale" || s.Coverage != "known" || len(report.Unassigned)+len(report.Excluded) != 0 {
		t.Fatalf("%+v", report)
	}
	slices.Reverse(rows)
	if !reflect.DeepEqual(run(t, all, rows...), report) {
		t.Fatal("input order changed the ledger")
	}
	for _, n := range []*Count{&total.Input, &total.CachedInput, &total.ReasoningOutput} {
		n.Value++
		conflict := run(t, all, launch, first, retry, total)
		want(t, conflict.Unassigned["turn_conflict"].Measured, 140)
		if conflict.Total.Coverage != "partial" || conflict.ByPhase["plan"].Measured != nil || conflict.Excluded["turn_conflict"] != 1 {
			t.Fatalf("%+v", conflict)
		}
		n.Value--
	}
	if r := run(t, all, total); r.Total.Measured != nil || r.Total.Turns+r.Total.Requests != 0 || r.Excluded["missing_requests"] != 1 {
		t.Fatal(r)
	}
	t.Log("100 + 40 = 140 measured, 110 input (60 cached), 30 output (6 reasoning), 120 estimated, 2 requests, 1 retry, 1 turn")
}

func TestWeekAcrossDST(t *testing.T) {
	// New York local midnights 2–9 March 2026, a 167-hour week.
	scope := all
	scope.Start = time.Date(2026, 3, 2, 5, 0, 0, 0, time.UTC)
	scope.End = time.Date(2026, 3, 9, 4, 0, 0, 0, time.UTC)
	const a, b = "private-session-a", "private-session-b"
	link := workflow(Launch, "L1", "A", "private-task-1", "plan", "executor")
	link.TurnID, link.At = "private-turn", scope.Start.Add(-2*time.Hour)
	prior := host("old", link.TurnID, a, 5, 2)
	prior.At = scope.Start.Add(-time.Minute)
	plan := host("p", link.TurnID, a, 80, 20)
	plan.At = scope.Start
	total := host("turn", link.TurnID, "", 85, 22)
	total.Kind = Turn
	exec := workflow(Estimate, "estimate", "B", "T2", "execute", "planner")
	exec.Tokens, exec.Session = Known(120), b
	receipt := workflow(Receipt, "save", "B", "T2", "execute", "planner")
	receipt.Session = b
	document := workflow(Document, "doc", "B", "T2", "execute", "")
	document.Tokens = Known(23)
	test := workflow(Launch, "L3", "C", "T3", "test", "tester")
	check := host("check", "t3", b, 10, 5)
	check.Attempt = "C"
	audit := workflow(Receipt, "audit1", "D", "T4", "audit", "auditor")
	audit2 := audit
	audit2.ID = "audit2"
	advice := workflow(Launch, "L5", "E", "T5", "advise", "advisor")
	advice.TurnID = "t5"
	advise := host("advise", "t5", a, 7, 3)
	shared1 := host("share-a", "shared", a, 4, 1)
	shared2 := host("share-b", "shared", b, 7, 2)
	foreign := workflow(Launch, "other", "F", "T6", "execute", "planner")
	foreign.PlanID, foreign.TurnID = "private-foreign", "other-turn"
	orphan := host("orphan", "other-turn", b, 10, 1)
	missing := host("unknown", "partial", a, 0, 7)
	missing.Input = Count{}
	different := host("p", link.TurnID, a, 60, 40)
	different.WorktreeID = "different"
	late := host("late", "late", a, 1000, 0)
	late.At = scope.End
	rows := []Evidence{link, prior, plan, total, exec, receipt, document, test, check, audit, audit2, advice, advise, shared1, shared2, foreign, orphan, missing, different, late}
	r := run(t, scope, rows...)
	want(t, r.Total.Measured, 150)
	want(t, r.Total.Estimated, 120)
	want(t, r.Total.DocumentTokens, 23)
	want(t, r.ByPhase["plan"].Measured, 100)
	want(t, r.ByPhase["test"].Measured, 15)
	want(t, r.ByPhase["advise"].Measured, 10)
	want(t, r.ByPhase["execute"].Estimated, 120)
	want(t, r.ByPhase["unclassified"].Measured, 25)
	want(t, r.ByRole["executor"].Measured, 100)
	want(t, r.ByRole["planner"].Estimated, 120)
	want(t, r.ByRole["tester"].Measured, 15)
	want(t, r.ByRole["advisor"].Measured, 10)
	want(t, r.BySource["codex"].Measured, 150)
	want(t, r.BySource["pyramid.document"].DocumentTokens, 23)
	want(t, r.Unassigned["shared_turn"].Measured, 14)
	want(t, r.Unassigned["foreign_plan"].Measured, 11)
	if r.Total.Requests != 7 || r.Total.Turns != 6 || r.Total.Tasks != 5 || r.Total.Receipts != 3 ||
		r.Total.Coverage != "partial" || r.Total.Missing["input"] != 1 || r.ByPhase["execute"].Measured != nil || r.ByRole["auditor"].Receipts != 2 ||
		r.ByPhase["audit"].Measured != nil || r.Excluded["foreign_plan"] != 1 || r.Excluded["foreign_worktree"] != 1 {
		t.Fatalf("%+v", r)
	}
	var sessions []int64
	for _, s := range r.BySession {
		if s.Measured != nil {
			sessions = append(sessions, *s.Measured)
		}
	}
	slices.Sort(sessions)
	if !slices.Equal(sessions, []int64{35, 115}) {
		t.Fatal(sessions)
	}
	data, err := json.Marshal(r)
	if err != nil || strings.Contains(string(data), "private-") {
		t.Fatal("private identifier in result", err)
	}
	for i := range rows {
		reordered := slices.Concat(rows[i:], rows[:i])
		if !reflect.DeepEqual(r, run(t, scope, reordered...)) {
			t.Fatalf("permutation %d", i)
		}
	}
	t.Log("weekly 150 measured = plan 100 + test 15 + advise 10 + unassigned 25, sessions 115 and 35, execute estimated 120 and document 23, 7 requests, 6 turns, 3 receipts, 5 tasks")
}

func TestDisputedKeysAndUnknowns(t *testing.T) {
	link := workflow(Launch, "launch", "attempt", "task", "test", "tester")
	link.TurnID = "id"
	request := host("request", "id", "session", 0, 0)
	turn := host("turn", "id", "", 0, 0)
	turn.Kind = Turn
	changed := turn
	changed.Input = Known(100)
	r := run(t, all, link, request, turn, changed)
	if r.Excluded["conflicting_replay"] != 1 || r.ByPhase["test"].Measured != nil || r.Unassigned["turn_conflict"].Requests != 1 {
		t.Fatal(r)
	}
	other := link
	other.Phase = "audit"
	for _, rows := range [][]Evidence{{link, other, request}, {other, link, request}} {
		r := run(t, all, rows...)
		if r.Excluded["conflicting_replay"] != 1 || r.Unassigned["shared_turn"].Requests != 1 {
			t.Fatal(r)
		}
	}
	other.ID, other.TurnID = "another", ""
	request.Attempt = link.Attempt
	if r := run(t, all, request, other, link); r.Unassigned["ambiguous_attempt"].Requests != 1 {
		t.Fatal(r)
	}
	request.Session, link.Session = "one", "two"
	if r := run(t, all, request, link); r.Unassigned["identity_conflict"].Requests != 1 {
		t.Fatal(r)
	}
	request.Session = link.Session
	unknown := request
	unknown.ID, unknown.Input, unknown.Role = "unknown", Count{}, "private-role"
	unknown.Attempt, unknown.TurnID = "", "second"
	partial := run(t, all, request, link, unknown)
	want(t, partial.Total.Measured, 0)
	if partial.Total.Missing["input"] != 1 || partial.Total.Coverage != "partial" || partial.ByRole[unclassified].Requests != 1 || partial.Total.Retries != nil {
		t.Fatal(partial)
	}
	// An unresolved estimate must survive arrival of a measured phase.
	estimate := workflow(Estimate, "e", "", "T", "execute", "executor")
	estimate.Tokens, estimate.PartialEstimate = Known(70), true
	before, after := run(t, all, estimate), run(t, all, estimate, request, link)
	if !reflect.DeepEqual(before.ByPhase["execute"], after.ByPhase["execute"]) || after.Total.Missing["estimate"] != 1 {
		t.Fatal(after)
	}
	empty := run(t, all)
	if empty.Total.Coverage != "unavailable" || empty.Total.Measured != nil || empty.Total.DocumentTokens != nil ||
		empty.Total.Estimated != nil || len(empty.ByPhase) != 5 || empty.Total.Freshness != "unknown" {
		t.Fatal(empty)
	}
}

func TestCutoffValidationAndConcurrentReplay(t *testing.T) {
	e := host("request", "turn", "session", 5, 4)
	next := e
	next.ID, next.At = "future", instant.Add(time.Nanosecond)
	scope := all
	scope.AsOf = instant
	rows := []Evidence{e, e, next}
	expected := run(t, scope, rows...)
	want(t, expected.Total.Measured, 9)
	for _, bad := range []Scope{{}, {WorktreeID: "a"}, {WorktreeID: "a", AsOf: instant, Start: instant}, {WorktreeID: "a", AsOf: instant, Start: instant, End: instant}} {
		if _, err := Analyze(bad, nil); err == nil {
			t.Fatal("invalid scope accepted")
		}
	}
	oversized := host("oversized", "other", "session", maxCount, 0)
	if _, err := Analyze(scope, []Evidence{e, oversized}); err == nil {
		t.Fatal("sum exceeded v1 range")
	}
	for _, bad := range []Evidence{
		host("negative", "id", "session", -1, 0), host("missing", "", "session", 1, 1),
		{WorktreeID: scope.WorktreeID, Source: "host", Kind: Request, ID: "bad"},
		{WorktreeID: scope.WorktreeID, Source: "host", Kind: "daily", ID: "daily", At: instant},
	} {
		if r := run(t, scope, bad); r.Excluded["invalid_evidence"] != 1 || r.Total.Measured != nil {
			t.Fatal(r)
		}
	}
	for range 8 {
		t.Run("same-input", func(t *testing.T) {
			t.Parallel()
			if got := run(t, scope, rows...); !reflect.DeepEqual(got, expected) {
				t.Fatal("different results on replay")
			}
		})
	}
}

func TestUndatedReceiptMustBeObservableByCutoff(t *testing.T) {
	request := host("response", "turn", "session", 80, 20)
	receipt := workflow(Receipt, "run", "", "task", "audit", "check")
	receipt.TurnID, receipt.At, receipt.ObservedAt = "turn", time.Time{}, instant.Add(time.Hour)
	for _, dated := range []bool{false, true} {
		scope := all
		scope.AsOf = instant
		if dated {
			scope.Start, scope.End = instant.Add(-time.Hour), instant.Add(time.Hour)
		}
		r := run(t, scope, receipt, request)
		if r.ByPhase["audit"].Requests != 0 || r.Total.Receipts != 0 || r.Unassigned["no_identity"].Requests != 1 {
			t.Fatal("a future receipt influenced attribution")
		}
		scope.AsOf = receipt.ObservedAt
		r = run(t, scope, receipt, request)
		if r.ByPhase["audit"].Requests != 1 || (r.Total.Receipts == 1) == dated {
			t.Fatal("observed receipt missing or given a false occurrence date")
		}
	}
}

func TestHostAttemptClaimedAcrossPlans(t *testing.T) {
	request := host("response", "turn", "session", 80, 20)
	request.Attempt = "shared"
	local := workflow(Launch, "local", "shared", "A", "plan", "plan")
	foreign := workflow(Launch, "foreign", "shared", "B", "execute", "execute")
	foreign.PlanID = "other"
	for _, rows := range [][]Evidence{{request, local, foreign}, {foreign, local, request}} {
		r := run(t, all, rows...)
		if r.ByPhase["plan"].Requests != 0 || r.Unassigned["ambiguous_attempt"].Requests != 1 || r.Excluded["foreign_plan"] != 1 {
			t.Fatal("unscoped host request acquired an ambiguous workflow")
		}
	}
	r := run(t, all, request, foreign)
	if r.Unassigned["foreign_plan"].Requests != 1 {
		t.Fatal("foreign-only attempt not flagged")
	}
	request.PlanID = all.PlanID
	if r := run(t, all, request, foreign, local); r.ByPhase["plan"].Requests != 1 {
		t.Fatal("lost explicitly scoped attempt")
	}
}
