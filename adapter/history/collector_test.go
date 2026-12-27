package history

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/engine/usage"
)

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (string, map[string]string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require(t, err)
	for _, d := range []string{"codex", "claude", "a", "b"} {
		require(t, os.Mkdir(filepath.Join(root, d), 0700))
	}
	return root, map[string]string{root + "/a": "A", root + "/b": "B"}
}
func save(t *testing.T, path, text string) {
	t.Helper()
	require(t, os.WriteFile(path, []byte(text), 0600))
}

const at = "2026-01-02T03:04:05Z"

func delta(n int) string {
	return fmt.Sprintf(`{"type":"event_msg","timestamp":"%s","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":80,"cached_input_tokens":40,"output_tokens":20,"reasoning_output_tokens":5,"total_tokens":100},"total_token_usage":{"total_tokens":%d}}}}`+"\n", at, n)
}
func session(root, session, turn string) string {
	return fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q}}
{"type":"turn_context","payload":{"turn_id":%q,"root_turn_id":"PARENT","model":"gpt-5.4-codex"}}
{"type":"response_item","payload":{"content":"PRIVATE_TEXT"}}
`, session, root, turn)
}
func read(t *testing.T, c *Collector, id string) View {
	t.Helper()
	v, err := c.Scan(t.Context(), id)
	require(t, err)
	return v
}

func TestReplayCopiesParallelAndScope(t *testing.T) {
	root, projects := fixture(t)
	dir := root + "/codex"
	a := session(root+"/a", "PRIVATE_SESSION", "t") + delta(100) + delta(100) + delta(200)
	save(t, dir+"/1.jsonl", a)
	save(t, dir+"/copy.jsonl", strings.ReplaceAll(a, "PRIVATE_SESSION", "resumed"))
	save(t, dir+"/sub.jsonl", session(root+"/a", "child", "other")+delta(100))
	save(t, dir+"/other.jsonl", session(root+"/b", "foreign", "foreign-turn")+delta(100))
	save(t, dir+"/outside.jsonl", session(root+"/a/child", "outside", "x")+delta(100))
	save(t, dir+"/redirect.jsonl", session(root+"/b", "separate", "t0")+fmt.Sprintf(`{"type":"turn_context","payload":{"cwd":%q,"turn_id":"x"}}`+"\n", root+"/not-approved")+delta(100))
	src := []Source{{"codex", dir}}
	c, err := New(src, projects)
	require(t, err)
	v := read(t, c, "A")
	if v.Partial || len(v.Rows) != 3 || len(read(t, c, "B").Rows) != 1 {
		t.Fatalf("wrong scope %d", len(v.Rows))
	}
	for _, r := range v.Rows {
		if r.Input.Value != 80 || r.Output.Value != 20 || r.CachedInput.Value != 40 || r.ReasoningOutput.Value != 5 || r.Model != "gpt-5-codex" {
			t.Fatal(r)
		}
	}
	body, err := json.Marshal(v)
	require(t, err)
	if strings.Contains(string(body), "PRIVATE") || strings.Contains(string(body), root) {
		t.Fatal("source data leaked")
	}
	b := read(t, c, "B")
	save(t, dir+"/1.jsonl", a+delta(300))
	if q := read(t, c, "A"); q.Stamp == v.Stamp || len(q.Rows) != 4 {
		t.Fatal("append missed")
	}
	if read(t, c, "B").Stamp != b.Stamp {
		t.Fatal("unrelated publication")
	}
	require(t, os.Remove(dir+"/1.jsonl"))
	restarted, err := New(src, projects)
	require(t, err)
	if read(t, c, "A").Stamp != read(t, restarted, "A").Stamp {
		t.Fatal("replay diverged")
	}
	save(t, dir+"/copy.jsonl", a+`{"type":"event_msg"`)
	if q := read(t, c, "A"); !q.Partial || len(q.Rows) != 3 {
		t.Fatal("incomplete record")
	}
	if q := read(t, c, "B"); q.Partial || b.Stamp != q.Stamp {
		t.Fatal("another project's partial line leaked")
	}
	save(t, dir+"/copy.jsonl", "")
	if q := read(t, c, "A"); q.Partial || len(q.Rows) != 1 {
		t.Fatal("truncation missed")
	}
	c.Forget("A")
	if len(read(t, c, "A").Rows) != 0 || len(read(t, c, "B").Rows) != 1 {
		t.Fatal("withdrawn grant survived")
	}
	for _, file := range c.cache {
		for _, r := range file.rows {
			if r.WorktreeID == "A" {
				t.Fatal("withdrawn rows remained in cache")
			}
		}
	}
}

func TestClaudeStreamingMessage(t *testing.T) {
	root, projects := fixture(t)
	dir := root + "/claude"
	msg := func(sec, out int) string {
		return fmt.Sprintf(`{"type":"assistant","sessionId":"private","timestamp":"2026-01-02T03:04:%02dZ","cwd":%q,"message":{"content":"PRIVATE","id":"msg","model":"claude-sonnet-4-6","usage":{"input_tokens":20,"output_tokens":%d,"cache_read_input_tokens":30,"cache_creation_input_tokens":10}}}`+"\n", sec, root+"/a", out)
	}
	save(t, dir+"/worker.jsonl", msg(1, 1)+msg(2, 5)+msg(2, 5))
	c, err := New([]Source{{"claude", dir}}, projects)
	require(t, err)
	v := read(t, c, "A")
	if v.Partial || len(v.Rows) != 1 {
		t.Fatal(v)
	}
	r := v.Rows[0]
	if r.Input.Value != 60 || r.Output.Value != 5 || r.CachedInput.Value != 30 || r.ReasoningOutput.Known || r.Model != "claude-sonnet" {
		t.Fatal(r)
	}
}

func TestReadOnlyDatabase(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			root, projects := fixture(t)
			path := root + "/opencode.db"
			db, err := sql.Open("sqlite", path)
			require(t, err)
			defer db.Close()
			exec := func(q string, args ...any) { _, err := db.Exec(q, args...); require(t, err) }
			exec("pragma journal_mode=wal")
			data := `{"path":{"cwd":"/fallback"},"model":{"id":"private.endpoint"},"modelID":"private.endpoint","role":"assistant","tokens":{"input":3,"output":4,"reasoning":2,"cache":{"read":5,"write":6}}}`
			data = strings.Replace(data, "/fallback", root+"/a", 1)
			if version == 2 {
				exec("create table session_v2(id,directory,fork_session_id,time_created)")
				exec("insert into session_v2 values('s',?,'old',200)", root+"/a")
				exec("create table session_message(id,session_id,type,time_created,data)")
				exec("insert into session_message values('one','s','assistant',100,?),('two','s','assistant',201,?),('user','s','user',202,?)", data, data, data)
			} else {
				exec("create table session(id,directory)")
				exec("insert into session values('s',?)", root+"/b")
				exec("create table message(id,session_id,time_created,data)")
				exec("insert into message values('two','s',201,?)", data)
			}
			c, err := New([]Source{{"opencode", path}}, projects)
			require(t, err)
			v := read(t, c, "A")
			if v.Partial || len(v.Rows) != 1 || len(read(t, c, "B").Rows) != 0 {
				t.Fatal(v)
			}
			r := v.Rows[0]
			if r.Model != "other" || r.Input.Value != 14 || r.Output.Value != 6 || r.CachedInput.Value != 5 || r.ReasoningOutput.Value != 2 {
				t.Fatal(r)
			}
			if version == 2 {
				exec("delete from session_message")
			} else {
				exec("delete from message")
			}
			if q := read(t, c, "A"); q.Partial || len(q.Rows) != 0 {
				t.Fatal("missed WAL update")
			}
		})
	}
}

func TestOverlapReceiptAndDispute(t *testing.T) {
	root, projects := fixture(t)
	dir := root + "/codex"
	save(t, dir+"/a.jsonl", session(root+"/a", "id", "t")+delta(100))
	c, err := New([]Source{{"codex", dir}}, projects)
	require(t, err)
	v := read(t, c, "A")
	e := v.Rows[0]
	if e.TurnID != digest("id", "t") {
		t.Fatal(e.TurnID)
	}
	link := usage.Evidence{Source: "pyramid.usage", ID: "receipt", Kind: usage.Receipt, WorktreeID: "A", At: e.At, Identity: usage.Identity{TurnID: e.TurnID, Phase: "execute", Role: "execute", PlanID: "plan"}}
	check := func(hook []usage.Evidence, want int64, partial bool) {
		rows, bad := v.Reconcile(hook)
		if bad != partial {
			t.Fatal(bad)
		}
		r, err := usage.Analyze(usage.Scope{WorktreeID: "A", PlanID: "plan", AsOf: e.At.Add(time.Hour)}, append(rows, link))
		require(t, err)
		if r.Total.Requests != 1 || *r.Total.Measured != want {
			t.Fatal(r.Total)
		}
		phase := "execute"
		if partial {
			phase = "unclassified"
		}
		if n := r.ByPhase[phase].Measured; n == nil || *n != want {
			t.Fatal(r.ByPhase)
		}
	}
	check(nil, 100, false)
	e.ModelKey, e.Model = "", ""
	e.ID = "hook"
	e.Session = "hook-owner"
	check([]usage.Evidence{e}, 100, false)
	merged, _ := v.Reconcile([]usage.Evidence{e})
	if merged[0].Model != "gpt-5-codex" || merged[0].ModelKey == "" {
		t.Fatal("agreement lost model")
	}
	e.CachedInput = usage.Known(39)
	check([]usage.Evidence{e}, 100, true)
	e.CachedInput = usage.Known(40)
	e.Output = usage.Known(19)
	check([]usage.Evidence{e}, 99, true)
}

func TestGrantsAndRedirects(t *testing.T) {
	root, projects := fixture(t)
	dir := root + "/codex"
	path := root + "/private.jsonl"
	save(t, path, session(root+"/a", "id", "t")+delta(100))
	require(t, os.Symlink(path, dir+"/link.jsonl"))
	require(t, os.Link(path, dir+"/hard.jsonl"))
	require(t, os.Symlink(dir, root+"/link"))
	for _, s := range []Source{{"codex", root}, {"codex", root + "/link"}, {"codex", root + "/a"}, {"unknown", dir}, {"opencode", dir}} {
		if _, err := New([]Source{s}, projects); err == nil {
			t.Fatal("accepted unsafe source")
		}
	}
	c, err := New([]Source{{"codex", dir}}, projects)
	require(t, err)
	if v := read(t, c, "A"); !v.Partial || len(v.Rows) != 0 {
		t.Fatal(v)
	}
	require(t, os.Rename(dir, dir+"-retired"))
	require(t, os.Mkdir(dir, 0700))
	save(t, dir+"/replacement.jsonl", session(root+"/a", "id", "t")+delta(100))
	if v := read(t, c, "A"); !v.Partial || len(v.Rows) != 0 {
		t.Fatal("followed replacement")
	}
}
