package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func sandbox(t *testing.T) Scope {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	t.Setenv("HOME", home)
	s := Scope{WorktreeID: "registered", Checkout: filepath.Join(home, "src"), AccountHome: filepath.Join(home, "Library/Application Support/orca/codex-accounts/alpha/home")}
	for _, p := range []string{s.Checkout, s.AccountHome} {
		check(t, os.MkdirAll(p, 0700))
	}
	return s
}
func put(t *testing.T, s Scope, request string, output int64) string {
	t.Helper()
	dir, err := s.folder()
	check(t, err)
	check(t, os.MkdirAll(dir, 0700))
	row := map[string]any{"inputTokens": 80, "outputTokens": output, "totalTokens": 80 + output, "cachedInputTokens": 40, "reasoningOutputTokens": 5}
	prefix, schema := digest("thread/turn"), turnSchema
	if request != "" {
		prefix += "-" + digest(request)
		row["origin"] = digest("orca/session")
		schema = requestSchema
	}
	material, err := json.Marshal(row)
	check(t, err)
	name := filepath.Join(dir, prefix+"-"+digest(string(material))+".json")
	row["schema"] = schema
	row["at"] = "2026-08-01T12:30:01.000Z"
	encoded, err := json.Marshal(row)
	check(t, err)
	check(t, os.WriteFile(name, encoded, 0600))
	return name
}

func TestReplayDistinctAttemptsAndScope(t *testing.T) {
	s := sandbox(t)
	put(t, s, "first", 20)
	put(t, s, "second", 25)
	other := s
	other.AccountHome = filepath.Join(os.Getenv("HOME"), "Library/Application Support/orca/codex-accounts/beta/home")
	check(t, os.MkdirAll(other.AccountHome, 0700))
	put(t, other, "unrelated", 40)
	other = s
	other.Checkout = filepath.Join(os.Getenv("HOME"), "other")
	check(t, os.MkdirAll(other.Checkout, 0700))
	put(t, other, "foreign", 50)
	data := map[string]Record{}
	receive := func(_ context.Context, w string, r Record) (bool, error) {
		if w != s.WorktreeID {
			t.Fatal("wrong scope")
		}
		b, err := r.Observation(w)
		check(t, err)
		if strings.Contains(string(b), "thread/turn") || strings.Contains(string(b), "orca/session") || strings.Contains(string(b), s.Checkout) || !strings.Contains(string(b), `"type":"codex.request"`) || strings.Contains(string(b), "phase") {
			t.Fatalf("projection %s", b)
		}
		prev, exists := data[r.ID]
		if exists && prev != r {
			t.Fatal("record changed")
		}
		data[r.ID] = r
		return !exists, nil
	}
	ctx := context.Background()
	fail := errors.New("offline")
	partial, err := Import(ctx, s, func(ctx context.Context, w string, r Record) (bool, error) {
		if len(data) == 1 {
			return false, fail
		}
		return receive(ctx, w, r)
	})
	if !errors.Is(err, fail) || partial != (Report{Imported: 1}) {
		t.Fatal(partial, err)
	}
	for _, want := range []Report{{Imported: 1, Replayed: 1}, {Replayed: 2}} {
		got, err := Import(ctx, s, receive)
		check(t, err)
		if got != want {
			t.Fatalf("%+v != %+v", got, want)
		}
	}
	var total int64
	for _, r := range data {
		total += r.Total
	}
	if total != 205 || len(data) != 2 {
		t.Fatal(total, len(data))
	}
	check(t, os.Rename(s.Checkout, s.Checkout+"-old"))
	check(t, os.Mkdir(s.Checkout, 0700))
	if got, err := Import(ctx, s, receive); err != nil || got != (Report{}) {
		t.Fatal("path reuse", got, err)
	}
}

func TestLegacyRequiresExplicitScopeAndRetainsFiles(t *testing.T) {
	s := sandbox(t)
	legacy := s
	legacy.AccountHome = ""
	legacy.Legacy = true
	old := put(t, legacy, "", 20)
	put(t, legacy, "old-request", 20)
	before, err := os.ReadFile(old)
	check(t, err)
	put(t, s, "", 20)
	accept := func(_ context.Context, w string, r Record) (bool, error) {
		raw, err := r.Observation(w)
		check(t, err)
		if strings.Contains(string(raw), "codex.turn") != (r.Request == "") {
			t.Fatal(string(raw))
		}
		r.At = "sensitive text"
		if _, err = r.Observation(w); err == nil {
			t.Fatal("invalid projection")
		}
		return true, nil
	}
	ctx := context.Background()
	if got, err := Import(ctx, s, accept); err != nil || got != (Report{Invalid: 1}) {
		t.Fatal(got, err)
	}
	if got, err := Import(ctx, legacy, accept); err != nil || got != (Report{Imported: 2}) {
		t.Fatal(got, err)
	}
	legacy.AccountHome = s.AccountHome
	if _, err := Import(ctx, legacy, accept); !errors.Is(err, ErrScope) {
		t.Fatal(err)
	}
	after, err := os.ReadFile(old)
	check(t, err)
	if string(after) != string(before) {
		t.Fatal("rewrote previous ledger")
	}
}

func TestInvalidAndConflictingRecordsAreIsolated(t *testing.T) {
	s := sandbox(t)
	good := put(t, s, "clean", 20)
	put(t, s, "conflict", 20)
	put(t, s, "conflict", 21)
	put(t, s, "conflict", 22)
	put(t, s, "subset-too-large", 4)
	path := put(t, s, "other", 20)
	check(t, os.Chmod(path, 0644))
	dir := filepath.Dir(path)
	check(t, os.Symlink(good, filepath.Join(dir, "redirect.json")))
	check(t, os.WriteFile(filepath.Join(dir, ".part"), []byte("waiting"), 0600))
	accept := func(_ context.Context, _ string, r Record) (bool, error) {
		if r.Request != digest("clean") {
			t.Fatal("unexpected record")
		}
		return true, nil
	}
	if got, err := Import(context.Background(), s, accept); err != nil || got != (Report{Imported: 1, Invalid: 3, Conflicts: 1}) {
		t.Fatal(got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Import(ctx, s, accept); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	check(t, os.Chmod(dir, 0755))
	if _, err := Import(context.Background(), s, accept); !errors.Is(err, ErrScope) {
		t.Fatal(err)
	}
	check(t, os.Chmod(dir, 0700))
	check(t, os.Rename(dir, dir+"-moved"))
	check(t, os.Symlink(dir+"-moved", dir))
	if _, err := Import(context.Background(), s, accept); !errors.Is(err, ErrScope) {
		t.Fatal(err)
	}
}

func TestStrictDecoding(t *testing.T) {
	s := sandbox(t)
	path := put(t, s, "one", 20)
	data, err := os.ReadFile(path)
	check(t, err)
	base := string(data)
	for _, bad := range []string{
		"", base + " null", base + strings.Repeat(" ", maxRecord), `{"outputTokens":20,` + base[1:], `{"private":true,` + base[1:],
		strings.Replace(base, ".000Z", ",000Z", 1), strings.Replace(base, requestSchema, turnSchema, 1),
		strings.Replace(base, `"outputTokens":20,`, "", 1),
	} {
		if _, ok := decode(filepath.Base(path), []byte(bad)); ok {
			t.Fatal("invalid field accepted")
		}
	}
	for _, bad := range []string{"null", "-1", "20.0", "false", "[]", "21", "10000000001", `"20"`} {
		b := strings.Replace(base, `"outputTokens":20`, `"outputTokens":`+bad, 1)
		if _, ok := decode(filepath.Base(path), []byte(b)); ok {
			t.Fatal(bad)
		}
	}
	for _, name := range []string{"", "one.json", digest("other") + path[0:3] + ".json", strings.Replace(filepath.Base(path), digest("one"), "BAD", 1)} {
		if _, ok := decode(name, data); ok {
			t.Fatal(name)
		}
	}
}
