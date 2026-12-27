package live

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/history"
	"github.com/KMerdan/pyramid-monitor/internal/refresh"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func TestHistorySubscriptionAndReport(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	t.Setenv("HOME", home)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, dir := range []string{"a/meta", "b/meta", "state", "sessions", "projects"} {
		must(t, os.MkdirAll(filepath.Join(home, dir), 0700))
	}
	db, err := store.Open(ctx, home+"/state")
	must(t, err)
	defer db.Close()
	register := func(name string) *store.Registration {
		r, err := db.Register(ctx, store.Project{Root: home + "/" + name, Metadata: "meta", Plain: true})
		must(t, err)
		return r
	}
	a, b := register("a"), register("b")
	write := func(name, text string) { must(t, os.WriteFile(home+"/"+name, []byte(text), 0600)) }
	codex := fmt.Sprintf(`{"type":"session_meta","payload":{"id":"secret-id","cwd":%q}}
{"type":"turn_context","payload":{"turn_id":"t","model":"gpt-5.4"}}
{"type":"event_msg","timestamp":"2026-01-05T00:00:00Z","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":80,"output_tokens":20,"cached_input_tokens":40,"reasoning_output_tokens":5},"total_token_usage":{"total_tokens":100}}}}
`, a.Root())
	write("sessions/a.jsonl", codex)
	other := strings.ReplaceAll(codex, a.Root(), b.Root())
	write("sessions/b.jsonl", strings.ReplaceAll(other, "secret-id", "session-b"))
	claude := fmt.Sprintf(`{"type":"assistant","sessionId":"secret-session","cwd":%q,"timestamp":"2026-01-06T12:00:00Z","message":{"content":"private words","id":"m","model":"claude-opus-4-6","usage":{"input_tokens":10,"cache_read_input_tokens":20,"output_tokens":5}}}
`, a.Root())
	opts := Options{History: []history.Source{{Kind: "codex", Path: home + "/sessions"}, {Kind: "claude", Path: home + "/projects"}}}
	src, stop, err := start(ctx, []*store.Registration{a, b}, opts, refresh.Config{Interval: 40 * time.Millisecond, PollOnly: true})
	must(t, err)
	defer stop()
	fetch := func(r *store.Registration) service.Snapshot { s, err := src.Snapshot(ctx, r); must(t, err); return s }
	assert := func(s service.Snapshot, key string, n uint64) {
		t.Helper()
		v := s.Metrics[key].Value
		if v == nil || *v != n {
			t.Fatalf("%s got %+v, want %d", key, s.Metrics[key], n)
		}
	}
	first := fetch(a)
	assert(first, "measured_tokens", 100)
	assert(first, "history.codex", 1)
	assert(first, "history.claude", 1)
	if first.Metrics["meter.codex"].Value != nil {
		t.Fatal("history implies hook access")
	}
	assert(first, "pyramid_tokens", 0)
	assert(first, "unassigned_tokens", 100)
	before := fetch(b)
	sub, closeSub, err := src.Subscribe(ctx, a, first.Cursor)
	must(t, err)
	defer closeSub()
	write("projects/a.jsonl", claude)
	select {
	case <-sub:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	now := fetch(a)
	if now.Cursor == first.Cursor || fetch(b).Cursor != before.Cursor {
		t.Fatal("wrong worktree refreshed")
	}
	for name, n := range map[string]uint64{"measured_tokens": 135, "unassigned_tokens": 135, "pyramid_tokens": 0, "requests": 2, "input_tokens": 110, "cached_input_tokens": 60, "output_tokens": 25, "reasoning_output_tokens": 5, "provider.codex": 100, "provider.claude": 35, "model.gpt-5": 100, "model.claude-opus": 35} {
		assert(now, name, n)
	}
	if now.Metrics["reasoning_output_tokens"].State != "partial" {
		t.Fatal("missing subset treated as zero")
	}
	body, err := json.Marshal(now)
	must(t, err)
	for _, private := range []string{"secret-", "private words", home} {
		if strings.Contains(string(body), private) {
			t.Fatal("source data crossed boundary")
		}
	}
	report, err := src.(*source).Report(ctx, a, time.Now().UTC(), service.Window{Start: "2026-01-05", End: "2026-01-12", TimeZone: "UTC"})
	must(t, err)
	assert(report, "usage.measured_tokens", 135)
	assert(report, "usage.unassigned_tokens", 135)
	if h, err := a.Snapshot(ctx); err != nil || h.Events != 0 {
		t.Fatal("imported history persisted")
	}
}
