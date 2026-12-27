//go:build hooktest

package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KMerdan/pyramid-monitor/adapter/codex"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Run the released hook and a real SQLite registration, without the plugin,
// a live account, a chat session or any other process using the temporary home.
func TestOfflineCountersToRegisteredHistory(t *testing.T) {
	ctx := t.Context()
	home, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	t.Setenv("HOME", home)
	checkout := filepath.Join(home, "project")
	state := filepath.Join(home, "db")
	account := filepath.Join(home, "Library/Application Support/orca/codex-accounts/selected/home")
	for _, p := range []string{account, state, filepath.Join(checkout, ".project")} {
		must(t, os.MkdirAll(p, 0700))
	}
	hook := filepath.Join(account, "pyramid-monitor/observe.py")
	must(t, os.Mkdir(filepath.Dir(hook), 0700))
	data, err := os.ReadFile("../../adapter/codex/hook/observe.py")
	must(t, err)
	must(t, os.WriteFile(hook, data, 0600))
	send := func(attempt int, session string) {
		t.Helper()
		event := map[string]any{"cwd": checkout, "hook_event_name": "PostModelRequest", "status": "completed", "kind": "sampling", "transcript_path": nil,
			"session_id": "thread_private", "thread_id": "thread_private", "request_id": "request_private", "attempt_number": attempt, "turn_id": "turn_private",
			"token_usage": map[string]int{"input_tokens": 80, "output_tokens": 20, "total_tokens": 100, "cached_input_tokens": 40, "reasoning_output_tokens": 5}}
		raw, e := json.Marshal(event)
		must(t, e)
		cmd := exec.CommandContext(ctx, "python3", "-I", "-B", hook)
		cmd.Stdin = bytes.NewReader(raw)
		cmd.Env = []string{"HOME=" + home, "CODEX_HOME=" + account, "ORCA_AGENT_SESSION_ID=" + session}
		b, err := cmd.CombinedOutput()
		must(t, err)
		if len(b) != 0 {
			t.Fatal("unexpected diagnostic output")
		}
	}

	// Store closed. Three deliveries of two requests, plus one excluded context.
	send(1, "A_private")
	send(2, "B_private")
	send(1, "A_private")
	send(3, "")
	db, err := store.Open(ctx, state)
	must(t, err)
	reg, err := db.Register(ctx, store.Project{Root: checkout, Metadata: ".project", Plain: true})
	must(t, err)
	id := reg.ID()
	got, err := Counters(ctx, reg, account, false)
	must(t, err)
	if got != (codex.Report{Imported: 2}) {
		t.Fatal(got)
	}
	before, err := reg.Snapshot(ctx)
	must(t, err)
	must(t, db.Close())

	db, err = store.Open(ctx, state)
	must(t, err)
	defer db.Close()
	reg, err = db.Resume(ctx, id, checkout)
	must(t, err)
	got, err = Counters(ctx, reg, account, false)
	must(t, err)
	after, err := reg.Snapshot(ctx)
	must(t, err)
	if got != (codex.Report{Replayed: 2}) || after != before || after.Events != 2 {
		t.Fatal(before, after, got)
	}
	send(3, "A_private")
	got, err = Counters(ctx, reg, account, false)
	must(t, err)
	if got != (codex.Report{Imported: 1, Replayed: 2}) {
		t.Fatal(got)
	}
	rows, err := reg.History(ctx, 0, 10)
	must(t, err)
	origins := map[string]bool{}
	for _, r := range rows {
		var obs struct {
			ID         string
			Data       map[string]int
			Provenance map[string]string
		}
		must(t, json.Unmarshal(r.Body, &obs))
		if obs.Data["input_tokens"] != 80 || obs.Data["output_tokens"] != 20 || len(obs.Data) != 2 || obs.Provenance["basis"] != "measured" {
			t.Fatal("unexpected count")
		}
		origins[obs.Provenance["evidence_id"]] = true
		if strings.Contains(string(r.Body), "_private") || strings.Contains(string(r.Body), home) {
			t.Fatal("unexpected source identifier")
		}
	}
	if len(rows) != 3 || len(origins) != 2 {
		t.Fatal(len(rows), len(origins))
	}
	must(t, db.Revoke(ctx, id))
	send(4, "B_private")
	if _, err := Counters(ctx, reg, account, false); !errors.Is(err, store.ErrScope) {
		t.Fatal("revoked", err)
	}
	t.Logf("offline 2 requests, restart +0, retry +1, %d origins, %d input + %d output, revoked read denied", len(origins), len(rows)*80, len(rows)*20)
}

// Cross two transaction boundaries. A partial last page must remain idempotent
// after an additional request lands earlier in the ledger.
func TestBoundedLedgerReplay(t *testing.T) {
	ctx := t.Context()
	home, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	t.Setenv("HOME", home)
	checkout := filepath.Join(home, "work")
	state := filepath.Join(home, "state")
	account := filepath.Join(home, "Library/Application Support/orca/codex-accounts/test/home")
	for _, p := range []string{account, state, filepath.Join(checkout, ".project")} {
		must(t, os.MkdirAll(p, 0700))
	}
	db, err := store.Open(ctx, state)
	must(t, err)
	defer db.Close()
	reg, err := db.Register(ctx, store.Project{Root: checkout, Metadata: ".project", Plain: true})
	must(t, err)
	produce := func(n int) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "python3", "-I", "-B", "-c", `import os, sys
from pathlib import Path
sys.path.insert(0, str(Path('../../adapter/codex/hook').resolve()))
from test_automatic import event
from observe import collect,directory_key
root, account = map(Path,sys.argv[1:3])
for i in range(int(sys.argv[3])):
    collect(dict(event(root),response_id=str(i)), "s", Path.home()/".local/state/pyramid-monitor/codex"/directory_key(account))`, checkout, account, fmt.Sprint(n))
		cmd.Env = []string{"HOME=" + home}
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(b))
		}
	}
	const count = store.MaxRows*2 + 1
	produce(count)
	for _, want := range []codex.Report{{Imported: count}, {Replayed: count}} {
		got, err := Counters(ctx, reg, account, false)
		must(t, err)
		if got != want {
			t.Fatal(got)
		}
	}
	produce(count + 1)
	got, err := Counters(ctx, reg, account, false)
	must(t, err)
	if got != (codex.Report{Imported: 1, Replayed: count}) {
		t.Fatal(got)
	}
}
