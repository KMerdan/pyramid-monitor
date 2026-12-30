package pyramid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const (
	paused   = "handoffs/HANDOFF-TASK-1-20261229T153422320058Z-DA8C9CCF.json"
	latest   = "events/EVENT-20261229T153422401603Z-BDB444CB.json"
	started  = "history/records/START-PLAN-001-4481BFA400.json"
	mismatch = "canonical files do not match the atomically published head"
)

// invalidReply is what the given query prints if Core refuses the project.
func invalidReply(flags []string, errs ...string) (code int, stdout string) {
	if len(flags) == 0 {
		data, _ := json.Marshal(map[string]any{"valid": false, "errors": errs, "plan_id": "PLAN-001"})
		return 1, string(data)
	}
	text := "Project validation failed:\n- " + strings.Join(errs, "\n- ")
	if flags[0] == "--continuation" {
		text = "Cannot inspect local recovery material: " + text
	}
	return 2, refusedReply(text)
}

// staged is a project whose next query ends like the given command after
// something happened to the files.
type staged struct {
	*trace
	*Reader
	meta      string
	meanwhile func()
	code      int
	stdout    string
}

func stage(t *testing.T, log *trace) *staged {
	t.Helper()
	s := &staged{trace: log, meta: filepath.Join(log.cfg.Root, ".pyramid")}
	for _, name := range []string{"plan.json", "state.json", "baseline.json", "assurance.json", "history/head.json", started, paused, latest, "reports/one.md", "reports/proof-artifacts/one",
		"graph.json", "ready.json", "history/index.json", "archives/old/plan.json", "events/note.txt", "handoffs/note.md"} {
		write(t, filepath.Join(s.meta, name), "{}")
	}
	var err error
	s.Reader, err = bind(t.Context(), log.cfg, func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
		before := len(log.calls)
		data, err := log.run(ctx, cmd)
		if err != nil || len(log.calls) == before || s.meanwhile == nil {
			return data, err
		}
		s.meanwhile()
		return failing(ctx, s.code, s.stdout, "")
	})
	must(t, err)
	return s
}

func (s *staged) at(name string) string { return filepath.Join(s.meta, name) }

// deed is something that can happen to a file or directory during a query.
type deed func(t *testing.T, path string)

func moment(t *testing.T, path string) { deny(t, path)() }
func entry(t *testing.T, path string) {
	write(t, filepath.Join(path, "temporary"), "")
	must(t, os.Remove(filepath.Join(path, "temporary")))
}
func appended(t *testing.T, path string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteString("\n")
	must(t, errors.Join(err, f.Close()))
}
func replaced(t *testing.T, path string) {
	data, err := os.ReadFile(path)
	must(t, err)
	write(t, path+".new", string(data))
	must(t, os.Rename(path+".new", path))
}
func within(act deed) deed {
	return func(t *testing.T, path string) { act(t, filepath.Dir(path)) }
}

// Core calls a file missing that it could not look up. If the file is there and
// something happened to it or its directory meanwhile, nobody can tell whether
// access was denied for that time. A file that is really missing or gone, and
// every write elsewhere, leaves the failure what it is.
func TestMissingButThere(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	const id = "HANDOFF-TASK-1-20261229T153422320058Z-DA8C9CCF"
	files := map[string][]string{
		paused:              {"task.paused event references missing handoff " + id, "TASK-1: missing active handoff file for " + id},
		latest:              {"head event is missing: EVENT-20261229T153422401603Z-BDB444CB"},
		started:             {"history record is missing: START-PLAN-001-4481BFA400"},
		"history/head.json": {".pyramid/history exists without history/head.json"},
	}
	elsewhere := func(name string) deed {
		return func(t *testing.T, path string) {
			root := path[:strings.Index(path, "/.pyramid/")]
			write(t, filepath.Join(root, name), "another")
		}
	}
	for release, start := range map[string]func(*testing.T, Config) *trace{"5.3.0": synthetic, "5.4.0": synthetic54, "refused snapshot": synthetic53s} {
		for name, words := range files {
			t.Run(release+" "+name, func(t *testing.T) {
				t.Parallel()
				s := stage(t, start(t, disposable(t)))
				path := s.at(name)
				if release != "5.4.0" {
					write(t, s.at("lock"), "")
				}
				for _, flags := range [][]string{nil, {"--status", "--full"}, {"--continuation"}, {"--parallel-ready", "--max-agents", "3"}} {
					for what, test := range map[string]struct {
						act    deed
						absent bool // before the query
						want   error
					}{
						"directory denied for a moment":  {within(moment), false, ErrUnsure},
						"entry came and went":            {within(entry), false, ErrUnsure},
						"appended":                       {appended, false, ErrUnsure},
						"replaced":                       {replaced, false, ErrUnsure},
						"came":                           {func(t *testing.T, path string) { write(t, path, "{}") }, true, ErrUnsure},
						"removed":                        {func(t *testing.T, path string) { must(t, os.Remove(path)) }, false, ErrInvalid},
						"came and went":                  {func(t *testing.T, path string) { write(t, path, "{}"); must(t, os.Remove(path)) }, true, ErrInvalid},
						"another head was published":     {func(t *testing.T, path string) { replaced(t, path); replaced(t, s.at("head.json")) }, false, ErrInvalid},
						"nothing":                        {func(*testing.T, string) {}, false, ErrInvalid},
						"missing":                        {func(*testing.T, string) {}, true, ErrInvalid},
						"missing while an entry came":    {within(entry), true, ErrInvalid},
						"missing, directory was denied":  {within(moment), true, ErrInvalid},
						"another file was written":       {elsewhere(".pyramid/note.txt"), false, ErrInvalid},
						"a generated file was written":   {elsewhere(".pyramid/graph.json"), false, ErrInvalid},
						"a source file was written":      {elsewhere("tracked"), false, ErrInvalid},
						"another file that Core reads":   {elsewhere(".pyramid/state.json"), false, ErrInvalid},
						"missing, others were written":   {elsewhere(".pyramid/plan.json"), true, ErrInvalid},
						"missing, handoffs were written": {elsewhere(".pyramid/handoffs/note.md"), true, ErrInvalid},
						"an index was written":           {elsewhere(".pyramid/history/index.json"), false, ErrInvalid},
					} {
						if test.absent {
							must(t, os.Remove(path))
						}
						s.meanwhile = func() { test.act(t, path) }
						s.code, s.stdout = invalidReply(flags, append([]string{mismatch}, words...)...)
						if _, err := s.query(t.Context(), flags...); !errors.Is(err, test.want) || errors.Is(err, ErrAccess) {
							t.Errorf("%s %v gave %v", what, flags, err)
						}
						s.meanwhile = nil
						write(t, path, "{}")
					}
				}
			})
		}
	}
}

// Only the exact words count, in the place where Core puts them, of a command
// that failed. A plan, a report or a file name can say the same.
func TestWordsForMissing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	s := stage(t, synthetic54(t, disposable(t)))
	const event = "head event is missing: EVENT-20261229T153422401603Z-BDB444CB"
	list := func(errs ...string) string {
		_, out := invalidReply(nil, errs...)
		return out
	}
	const failed = "Project validation failed:\n- "
	for name, test := range map[string]struct {
		code   int
		stdout string
		want   error
	}{
		"alone":                  {1, list(event), ErrUnsure},
		"last of several":        {1, list(mismatch, "another error", event), ErrUnsure},
		"another query":          {2, refusedReply(failed + event), ErrUnsure},
		"within a list":          {2, refusedReply(failed + mismatch + "\n- " + event + "\n- another error"), ErrUnsure},
		"another exit code":      {3, list(event), ErrUnsure},
		"success":                {0, list(event), nil},
		"valid":                  {1, strings.Replace(list(event), "false", "true", 1), ErrInvalid},
		"no word about validity": {1, `{"errors":["` + event + `"]}`, ErrInvalid},
		"ok":                     {2, strings.Replace(refusedReply(failed+event), "false", "true", 1), ErrInvalid},
		"no word about success":  {2, `{"error":"Project validation failed:\n- ` + event + `"}`, ErrInvalid},
		"without the heading":    {2, refusedReply(event), ErrInvalid},
		"another heading":        {2, refusedReply("History validation failed:\n- " + event), ErrInvalid},
		"behind other words":     {2, refusedReply("The report says Project validation failed:\n- " + event), ErrInvalid},
		"in another field":       {1, `{"valid":false,"errors":[],"plan_id":"` + event + `"}`, ErrInvalid},
		"only the mismatch":      {1, list(mismatch), ErrInvalid},
		"another file":           {1, list("head event is missing: EVENT-20261229T000000000000Z-00000000"), ErrInvalid},
		"quoted":                 {1, list("node TASK-1 says head event is missing: EVENT-20261229T153422401603Z-BDB444CB"), ErrInvalid},
		"more behind it":         {1, list(event + " since yesterday"), ErrInvalid},
		"a second line":          {1, list(event + "\n"), ErrInvalid},
		"damaged, not missing":   {1, list("head event hash mismatch: EVENT-20261229T153422401603Z-BDB444CB"), ErrInvalid},
		"a way out":              {1, list("history record is missing: ../../events/EVENT-20261229T153422401603Z-BDB444CB"), ErrInvalid},
		"another kind of name":   {1, list("head event is missing: head"), ErrInvalid},
		"one error, not a list":  {1, `{"valid":false,"errors":"` + event + `"}`, ErrInvalid},
		"two answers":            {1, list(event) + list(event), ErrInvalid},
		"cut short":              {1, list(event)[:40], ErrInvalid},
		"nothing":                {1, "", ErrInvalid},
	} {
		s.meanwhile = func() { deny(t, s.at("events"))() }
		s.code, s.stdout = test.code, test.stdout
		if _, err := s.query(t.Context()); !errors.Is(err, test.want) || err == nil != (test.want == nil) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The directory above can be the one that was denied.
	s.code, s.stdout = 1, list("history record is missing: START-PLAN-001-4481BFA400")
	s.meanwhile = func() { deny(t, s.at("history"))() }
	if _, err := s.query(t.Context()); err != ErrUnsure {
		t.Errorf("a denied history gave %v", err)
	}
	// Whoever finds a place denied right after the query need not guess.
	s.stdout = list(event)
	restore := func() {}
	s.meanwhile = func() { restore = deny(t, s.at("events")) }
	if _, err := s.query(t.Context()); err != ErrAccess {
		t.Errorf("a place that is still denied gave %v", err)
	}
	restore()
	s.meanwhile = func() { deny(t, s.at("events"))() }
	// Core named the denial. That goes first.
	s.stdout = refusedReply("[Errno 13] Permission denied: '" + s.at("events") + "'")
	if _, err := s.query(t.Context()); err != ErrAccess {
		t.Errorf("a reported denial gave %v", err)
	}
	// Whoever stops the query did not learn anything.
	ctx, stop := context.WithCancel(t.Context())
	s.stdout = list(event)
	s.meanwhile = func() { deny(t, s.at("events"))(); stop() }
	if _, err := s.query(ctx); err != context.Canceled {
		t.Errorf("a stopped query gave %v", err)
	}
}

// Released 5.3.0 reads without the lock. A restore can take the handoffs away
// just while it looks for them, which is an ordinary change. It holds the lock
// for that and publishes another head. From 5.4 no command can write meanwhile.
func TestMissingDuringAnOrdinaryChange(t *testing.T) {
	words := "task.paused event references missing handoff " + strings.TrimSuffix(filepath.Base(paused), ".json")
	for release, start := range map[string]func(*testing.T, Config) *trace{"5.3.0": synthetic, "5.4.0": synthetic54} {
		for name, change := range map[string]func(t *testing.T, s *staged){
			"head": func(t *testing.T, s *staged) { replaced(t, s.at("head.json")) },
			"lock": func(t *testing.T, s *staged) { replaced(t, s.at("lock")) },
			"busy": func(t *testing.T, s *staged) {
				f, err := flock(t, s.trace.cfg, syscall.LOCK_EX)
				if release == "5.4.0" {
					if err == nil {
						t.Error("a writer could start during a query")
					}
					return
				}
				must(t, err)
				t.Cleanup(func() { f.Close() })
			},
		} {
			t.Run(release+" "+name, func(t *testing.T) {
				s := stage(t, start(t, disposable(t)))
				write(t, s.at("lock"), "")
				s.meanwhile = func() { replaced(t, s.at(paused)); change(t, s) }
				s.code, s.stdout = invalidReply(nil, words)
				want := ErrInvalid
				if release == "5.4.0" && name != "head" {
					want = ErrUnsure
				}
				if _, err := s.query(t.Context()); !errors.Is(err, want) {
					t.Errorf("got %v", err)
				}
			})
		}
	}
}

// A snapshot does not say what it could not read. No Core command can have
// been in its way. If something that it needs changed all the same, the reading
// cannot be confirmed.
func TestUnavailableSnapshot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	fresh := recordedReplies(t)["pln-01-fresh"]
	log := synthetic53s(t, disposable(t))
	s := stage(t, log)
	publish(t, log.cfg, fresh.Reply)
	write(t, s.at(latest), `{"schema":"pyramid-event-v1","id":"EVENT-20261229T153422401603Z-BDB444CB","type":"other","at":"2026-12-29T00:00:00Z"}`)
	write(t, s.at("lock"), "")
	write(t, s.at("events/note.txt"), "")
	log.respond = func(string) string { return fresh.text() }
	unavailable := strings.Replace(metadata, "changed", "unavailable", 1)
	read := func(what string, act func(), code int, stdout string, want error, calls int) {
		t.Helper()
		s.meanwhile, s.code, s.stdout, log.calls = act, code, stdout, nil
		if view, err := s.Read(t.Context(), fixedClock); !errors.Is(err, want) || errors.Is(err, ErrAccess) || view.WorktreeID != "" || len(log.calls) != calls {
			t.Errorf("%s gave %v after %q", what, err, log.calls)
		}
	}
	for _, name := range []string{"state.json", "plan.json", "project.json", "head.json", "baseline.json", "assurance.json", "history/head.json", "lock", latest, paused, started, "reports/one.md", "reports/proof-artifacts/one"} {
		for what, act := range map[string]deed{"denied for a moment": moment, "appended": appended, "replaced": replaced} {
			read(name+" "+what, func() { act(t, s.at(name)) }, 2, unavailable, ErrUnsure, 1)
		}
	}
	for _, name := range []string{"events", "handoffs", "reports", "reports/proof-artifacts", "history", "history/records"} {
		for what, act := range map[string]deed{"denied for a moment": moment, "with an entry that came and went": entry} {
			read(name+" "+what, func() { act(t, s.at(name)) }, 2, unavailable, ErrUnsure, 1)
		}
	}
	// Nothing changed. That is a lasting fault, or some command kept readers
	// out for a moment, so ask again.
	read("no change", func() {}, 2, unavailable, ErrInvalid, 2)
	read("a source file", func() { write(t, filepath.Join(log.cfg.Root, "tracked"), "edited") }, 2, unavailable, ErrInvalid, 2)
	for _, name := range []string{"note.txt", "graph.json", "ready.json", "archives/old/plan.json", "model-runs/one", "history/index.json", "events/note.txt", "handoffs/note.md"} {
		read(name, func() { write(t, s.at(name), fmt.Sprint("another ", name)) }, 2, unavailable, ErrChanged, 1)
	}
	must(t, os.Remove(s.at("baseline.json")))
	read("no baseline", func() {}, 2, unavailable, ErrInvalid, 2)
	read("no baseline and another file", func() { write(t, s.at("note.txt"), "more") }, 2, unavailable, ErrChanged, 1)
	// Any other reply means what it says.
	state := func() { appended(t, s.at("state.json")) }
	read("changed", state, 2, metadata, ErrChanged, 1)
	read("unsupported", state, 2, strings.NewReplacer("retry", "unsupported", "changed", "contract").Replace(metadata), ErrChanged, 1)
	read("another exit code", state, 1, unavailable, ErrChanged, 1)
	read("a later schema", state, 2, strings.Replace(unavailable, "-v1", "-v2", 1), ErrChanged, 1)
	read("without the ability", state, 2, strings.Replace(unavailable, "true", "false", 1), ErrChanged, 1)
	read("an answer", state, 0, string(fresh.Reply), ErrChanged, 1)

	// No reader asks while a Core command writes, and none can start meanwhile.
	f, err := flock(t, log.cfg, syscall.LOCK_EX)
	must(t, err)
	read("a busy project", state, 2, unavailable, ErrBusy, 0)
	f.Close()
	read("a waiting command", func() {
		if f, err := flock(t, log.cfg, syscall.LOCK_EX); err == nil {
			f.Close()
			t.Error("a writer could start during a snapshot")
		}
		f, err := flock(t, log.cfg, syscall.LOCK_SH) // Core's own
		must(t, err)
		f.Close()
	}, 2, unavailable, ErrInvalid, 2)

	// A copy has no lock before its first change. That change is an ordinary
	// one. Without it the same holds as with a lock.
	must(t, os.Remove(s.at("lock")))
	read("state without a lock", state, 2, unavailable, ErrUnsure, 1)
	read("another head without a lock", func() { state(); replaced(t, s.at("head.json")) }, 2, unavailable, ErrChanged, 1)
	read("the first change", func() { state(); write(t, s.at("lock"), "") }, 2, unavailable, ErrChanged, 1)
	must(t, os.Remove(s.at("lock")))
	s.meanwhile, log.calls = nil, nil
	if view, err := s.Read(t.Context(), fixedClock); err != nil || !view.Atomic || !slices.Equal(log.calls, []string{atomic}) {
		t.Errorf("no reading without a lock, %v after %q", err, log.calls)
	}
	if _, err := os.Lstat(s.at("lock")); !os.IsNotExist(err) {
		t.Error("created a lock file")
	}
}

// A place that is still denied is a denial, whatever Core said about it. A
// marker that turns up meanwhile does not hide what the reply means.
func TestUnsureBesideOtherTrouble(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	s := stage(t, synthetic54(t, disposable(t)))
	s.code, s.stdout = invalidReply(nil, "head event is missing: "+strings.TrimSuffix(filepath.Base(latest), ".json"))
	restore := func() {}
	s.meanwhile = func() { restore = deny(t, s.at("events")) }
	if _, err := s.Read(t.Context(), fixedClock); !errors.Is(err, ErrAccess) {
		t.Errorf("a lasting denial gave %v", err)
	}
	restore()
	s.meanwhile = func() { entry(t, s.at("events")); write(t, s.at(selectionMarker), "{}") }
	if _, err := s.Read(t.Context(), fixedClock); err != ErrUnsure {
		t.Errorf("an interruption during the query gave %v", err)
	}
	if text := Diagnosis(ErrUnsure); text == "" || strings.Contains(strings.ToLower(text), "permission") || strings.Contains(text, "denied") || errors.Is(ErrUnsure, ErrAccess) || errors.Is(ErrUnsure, ErrScope) {
		t.Errorf("claims to know the reason: %q", text)
	}
}
