package pyramid

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	"github.com/KMerdan/pyramid-monitor/adapter/history"
	"github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	account "github.com/KMerdan/pyramid-monitor/internal/usage"
)

// These constants were computed independently with Core's Python canonical
// JSON recipe. No production Go digest helper generates an expected value.
const (
	policyDigest = "579f00717024dfaf1e5532b28ef2fbbeb70baddc82b77628f500cee6cafc4cd4"
	workerTurn   = "ee94356b1be1b8795b14eee859644987380df3a503275d8580c9fff4c8f5aa0d"
	auditName    = "bc719d07d5034c67997979c2ae18d91f9a1ed7d27321cdfa3fd22db8a7e07201.json"
	reviewName   = "b891b48e68a0f9f2caf47ba63f867359f310536386bc021ffa49807e641041b2.json"
	foreignName  = "34bdbd65583d700044cbd1fd4484120a2d699ae59672d23ea22bb4e27c2df6f1.json"
	usagePlan    = `{"plan_id":"PLAN-001","revision":2,"model_policy":{"roles":{"execute":"beta","check":"review","advise":"delta","plan":"alpha"},"host":"codex"}}`
	auditRun     = `{"schema":"pyramid-model-run-v1","binding":{"host":"codex","role":"check","model":"review","operation":"audit","node":"TASK-1","plan_id":"PLAN-001","policy_sha256":"` + policyDigest + `","guard":"private-guard"},"output_sha256":"ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff","observation":{"session":"private-thread","turn":"private-turn","requested":"review","effective":"review"},"continuation_notes":["private-notes"]}`
	estimateRun  = `{"schema":"pyramid-estimate-v1","at":"2026-12-26T00:00:00Z","operation":"work","role":"execute","input":80,"output":40,"plan_id":"PLAN-001","node":"TASK-2","policy_sha256":"` + policyDigest + `"}`
)

func usageFixture(t *testing.T) (*Reader, publication, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	r := &Reader{config: Config{Root: dir, WorktreeID: "fixture"}}
	p := publication{binding: binding{plan: "PLAN-001"}, context: Context{PlanID: "PLAN-001", PlanRevision: 2}}
	runs := filepath.Join(dir, ".pyramid", "model-runs")
	write(t, filepath.Join(dir, ".pyramid", "plan.json"), usagePlan)
	write(t, filepath.Join(runs, auditName), auditRun)
	return r, p, runs
}

func workerHistory(t *testing.T) []store.Record {
	t.Helper()
	request := strings.Repeat("b", 64)
	row := codex.Record{Turn: workerTurn, Request: request, Origin: strings.Repeat("a", 64),
		ID: fmt.Sprintf("%x", sha256.Sum256([]byte("orca-codex-request-v1:"+workerTurn+":"+request))),
		At: "2026-12-26T00:00:00.000Z", Input: 80, Output: 20, Total: 100, CachedInput: 40, ReasoningOutput: 5}
	b, err := row.Observation("fixture")
	must(t, err)
	return []store.Record{{Body: b}}
}

func TestUsageJoinsHashedWorkerAndUntimedReceipt(t *testing.T) {
	r, p, runs := usageFixture(t)
	ctx := t.Context()
	write(t, filepath.Join(runs, "notes", auditName), "private")
	write(t, filepath.Join(runs, "helpers", auditName), auditRun)
	write(t, filepath.Join(runs, strings.Repeat("0", 64)+".json"), auditRun)
	write(t, filepath.Join(runs, "estimates", strings.Repeat("a", 32)+".json"), estimateRun)
	write(t, filepath.Join(runs, "estimates", strings.Repeat("b", 32)+".json"), strings.Replace(estimateRun, `"output":40`, `"output":null`, 1))
	write(t, filepath.Join(runs, "estimates", strings.Repeat("c", 32)+".json"), strings.Replace(estimateRun, policyDigest, strings.Repeat("0", 64), 1))
	write(t, filepath.Join(runs, "estimates", strings.Repeat("d", 32)+".json"), strings.Replace(estimateRun, "80", "-1", 1))
	before, err := inventory(ctx, r.config.Root)
	must(t, err)
	rows, err := r.usage(ctx, p, fixedClock)
	must(t, err)
	again, err := r.usage(ctx, p, fixedClock)
	must(t, err)
	after, err := inventory(ctx, r.config.Root)
	must(t, err)
	if before != after || !reflect.DeepEqual(again, rows) || len(rows) != 3 || rows[0].Kind != usage.Receipt ||
		!rows[0].At.IsZero() || rows[0].TurnID != workerTurn || rows[0].SharedTurn {
		t.Fatal("bad usage projection", len(rows))
	}
	raw, err := json.Marshal(rows)
	must(t, err)
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "TASK-") {
		t.Fatal("raw identifier in usage evidence")
	}
	history := workerHistory(t)
	for _, dated := range []bool{false, true} {
		var start, end time.Time
		if dated {
			end = fixedClock
			start = end.AddDate(0, 0, -7)
		}
		report, err := account.Analyze("fixture", "PLAN-001", history, start, end, fixedClock, rows...)
		must(t, err)
		if (report.Total.Receipts == 1) == dated || report.Total.Requests != 1 || report.Total.Attempts != 0 ||
			*report.ByPhase["audit"].Measured != 100 || *report.ByRole["check"].Measured != 100 ||
			*report.ByPhase["execute"].Estimated != 200 || report.Total.Missing["estimate"] != 1 || report.Total.Coverage != "partial" {
			t.Fatalf("dated=%v %+v", dated, report)
		}
		m := account.Metrics(report)["estimated_tokens.execute"]
		if m.State != "partial" || *m.Value != 200 {
			t.Fatal(m)
		}
	}
	t.Log("digest-joined 100 measured audit / Check, 120 + 80 partial execution estimate, 1 undated receipt, 0 receipts in week")
}

// Core 5.4 keeps the receipt of an earlier Check when a later one returns an
// equal result. Both are runs with turns of their own. The digests in these
// names come from Core's kept_name.
func TestKeptReceipts(t *testing.T) {
	r, p, runs := usageFixture(t)
	const other, same = "ebee4e10f7bf05a4", "7fdbeeccc7e7aa7a"
	earlier := strings.NewReplacer(`"private-turn"`, `"earlier-turn"`, `"continuation_notes"`, `"seconds":1.5,"note":"<ü> & \u00e9","continuation_notes"`).Replace(auditRun)
	beside := func(part string) string { return strings.TrimSuffix(auditName, "json") + part + ".json" }
	count := func(want ...string) {
		t.Helper()
		rows, err := r.usage(t.Context(), p, fixedClock)
		must(t, err)
		var turns []string
		ids := map[string]bool{}
		for _, e := range rows {
			if e.Kind != usage.Receipt || e.SharedTurn || e.Phase != "audit" || ids[e.ID] {
				t.Fatalf("unexpected evidence %+v", e)
			}
			ids[e.ID] = true
			turns = append(turns, e.TurnID)
		}
		if !reflect.DeepEqual(turns, want) {
			t.Fatalf("counted %q", turns)
		}
	}
	const earlierTurn = "0ca8e3f11dce4518a6574504aa332d7c417404ffcaa14d82687c290766cf3b12"
	count(workerTurn)
	write(t, filepath.Join(runs, beside(other)), earlier)
	count(earlierTurn, workerTurn)
	// The same run under both names is one run.
	write(t, filepath.Join(runs, beside(same)), auditRun)
	count(workerTurn, earlierTurn)
	// A name that does not fit its content proves nothing.
	write(t, filepath.Join(runs, beside(strings.Repeat("0", 16))), earlier)
	write(t, filepath.Join(runs, beside(strings.ToUpper(other))), earlier)
	write(t, filepath.Join(runs, beside(other+".old")), earlier)
	write(t, filepath.Join(runs, strings.Repeat("0", 64)+"."+other+".json"), earlier)
	write(t, filepath.Join(runs, "estimates", strings.Repeat("a", 32)+"."+other+".json"), estimateRun)
	count(workerTurn, earlierTurn)
}

func TestUsageRejectsTurnReuseInvalidBindingsAndRedirects(t *testing.T) {
	ctx := t.Context()
	review := strings.Replace(auditRun, `"operation":"audit"`, `"operation":"review"`, 1)
	foreign := strings.NewReplacer(`"operation":"audit"`, `"operation":"work"`, "PLAN-001", "OTHER").Replace(auditRun)
	for _, tc := range []struct {
		name, data string
		want       int
	}{{reviewName, review, 2}, {foreignName, foreign, 1}} {
		r, p, runs := usageFixture(t)
		write(t, filepath.Join(runs, tc.name), tc.data)
		rows, err := r.usage(ctx, p, fixedClock)
		must(t, err)
		if len(rows) != tc.want || !rows[0].SharedTurn {
			t.Fatal("unsafe shared turn")
		}
		report, err := account.Analyze("fixture", "PLAN-001", workerHistory(t), time.Time{}, time.Time{}, fixedClock, rows...)
		must(t, err)
		if report.ByPhase["audit"].Measured != nil || report.ByPhase["test"].Measured != nil || report.Unassigned["shared_turn"].Requests != 1 {
			t.Fatal(report)
		}
	}
	r, p, runs := usageFixture(t)
	for _, bad := range []string{
		strings.Replace(auditRun, `"effective":"review"`, `"effective":"other"`, 1),
		strings.Replace(auditRun, "private-guard", "changed", 1),
		strings.Replace(auditRun, `"session":`, `"session":"other","session":`, 1),
	} {
		write(t, filepath.Join(runs, auditName), bad)
		rows, err := r.usage(ctx, p, fixedClock)
		must(t, err)
		if len(rows) > 0 {
			t.Fatal("unsafe binding")
		}
	}
	write(t, filepath.Join(runs, auditName), auditRun)
	write(t, filepath.Join(runs, "..", "plan.json"), strings.Replace(usagePlan, "alpha", "different", 1))
	if rows, err := r.usage(ctx, p, fixedClock); err != nil || len(rows) != 0 {
		t.Fatal("stale policy")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.usage(cancelled, p, fixedClock); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	must(t, os.Symlink(runs, filepath.Join(runs, "estimates")))
	if _, err := r.usage(ctx, p, fixedClock); !errors.Is(err, ErrScope) {
		t.Fatal(err)
	}
}

// Core 5.4 can change the models of a running plan. Earlier runs keep the
// policy they were approved under and must neither vanish nor match the new one.
func TestEarlierSelectionKeepsItsUsage(t *testing.T) {
	const (
		current = "70ee6d16b41e4ccb5d6d4b8488146598f548c8ac66a83d25ca3d750c2992312d"
		newName = "6c216ec9a0d43fd8d2da00898639ae81e224ed0e57ba7864d0b64a2cd6609674.json"
		badName = "693e7f1304a21ce6e7e1ba664680318830e09fd2304860ca949bcbf0ed7fb098.json"
		newPlan = `{"plan_id":"PLAN-001","revision":2,"model_policy":{"host":"claude","roles":{"plan":"one","execute":"two","check":"three","advise":"four"},"resolved":{"plan":"claude-one","execute":"claude-two[1m]","check":"claude-three","advise":"claude-four"}}}`
		newRun  = `{"schema":"pyramid-model-run-v1","binding":{"host":"claude","role":"check","model":"three","resolved":"claude-three","operation":"audit","node":"TASK-1","plan_id":"PLAN-001","policy_sha256":"` + current + `","guard":"private-guard","selection_generation":"EVENT-PRIVATE"},"output_sha256":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","observation":{"session":"later-thread","turn":"later-turn","requested":"three","effective":"claude-three"}}`
		// The new model name under the earlier policy.
		badRun = `{"schema":"pyramid-model-run-v1","binding":{"host":"codex","role":"check","model":"three","operation":"audit","node":"TASK-1","plan_id":"PLAN-001","policy_sha256":"` + policyDigest + `","guard":"private-guard"},"output_sha256":"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd","observation":{"session":"s","turn":"t","requested":"three","effective":"three"}}`
	)
	r, p, runs := usageFixture(t)
	write(t, filepath.Join(runs, "..", "plan.json"), newPlan)
	write(t, filepath.Join(runs, newName), newRun)
	write(t, filepath.Join(runs, badName), badRun)
	write(t, filepath.Join(runs, "estimates", strings.Repeat("a", 32)+".json"), estimateRun)
	count := func(want int, earlier ...routingPolicy) []usage.Evidence {
		t.Helper()
		rows, err := r.usage(t.Context(), p, fixedClock, earlier...)
		must(t, err)
		if len(rows) != want {
			t.Fatalf("expected %d rows, got %d", want, len(rows))
		}
		return rows
	}
	count(1)
	old := routingPolicy{"PLAN-001", policyDigest, "codex", map[string]string{"plan": "alpha", "execute": "beta", "check": "review", "advise": "delta"}, nil}
	rows := count(3, old)
	for _, e := range rows {
		if e.SharedTurn || e.WorktreeID != "fixture" {
			t.Fatal("selections mixed")
		}
	}
	report, err := account.Analyze("fixture", "PLAN-001", workerHistory(t), time.Time{}, time.Time{}, fixedClock, rows...)
	must(t, err)
	if report.Total.Receipts != 2 || *report.ByPhase["audit"].Measured != 100 || *report.ByPhase["execute"].Estimated != 120 {
		t.Fatalf("lost the usage of an earlier selection: %+v", report)
	}
	foreign := old
	foreign.plan = "PLAN-002"
	count(1, foreign)
}

// Exercise the real receipt reader and history adapter together. A request
// in the same checkout but outside this turn must stay unassigned.
func TestHistoryAndCoreReceiptAgreeOnSessionTurnAndModel(t *testing.T) {
	r, p, _ := usageFixture(t)
	links, err := r.usage(t.Context(), p, fixedClock)
	must(t, err)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	for _, model := range []string{"review", "other-model"} {
		text := fmt.Sprintf(`{"type":"session_meta","payload":{"cwd":%q,"id":"private-thread"}}
{"type":"turn_context","payload":{"turn_id":"private-turn","model":%q}}
{"type":"event_msg","timestamp":"2026-12-26T00:00:00Z","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":80,"output_tokens":20},"total_token_usage":{"total_tokens":100}}}}
{"type":"turn_context","payload":{"turn_id":"another-turn","model":"review"}}
{"type":"event_msg","timestamp":"2026-12-26T00:00:01Z","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":25,"output_tokens":15},"total_token_usage":{"total_tokens":140}}}}
`, r.config.Root, model)
		must(t, os.WriteFile(filepath.Join(dir, "usage.jsonl"), []byte(text), 0600))
		c, err := history.New([]history.Source{{Kind: "codex", Path: dir}}, map[string]string{r.config.Root: "fixture"})
		must(t, err)
		v, err := c.Scan(t.Context(), "fixture")
		must(t, err)
		report, err := account.Analyze("fixture", "PLAN-001", nil, time.Time{}, time.Time{}, fixedClock, append(v.Rows, links...)...)
		must(t, err)
		got := account.ObservedMetrics(report)
		var linked uint64
		if model == "review" {
			linked = 100
		}
		if got["measured_tokens"].Value == nil || *got["measured_tokens"].Value != 140 ||
			*got["pyramid_tokens"].Value != linked || *got["unassigned_tokens"].Value != 140-linked {
			t.Fatal(got)
		}
		if model == "review" && *got["measured_tokens.audit"].Value != 100 {
			t.Fatal("incorrect stage")
		}
	}
}
