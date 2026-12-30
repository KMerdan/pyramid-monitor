package pyramid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// failing ends like a real command that wrote to both outputs, whatever the
// texts hold.
func failing(ctx context.Context, code int, stdout, stderr string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `printf %s "$OUT"; printf %s "$ERR" >&2; exit "$CODE"`)
	cmd.Env = []string{"OUT=" + stdout, "ERR=" + stderr, fmt.Sprint("CODE=", code)}
	return execute(ctx, cmd)
}

// crash is what Python prints for an exception that nobody caught.
func crash(last string) string {
	return "Traceback (most recent call last):\n  File \"/runtime/scripts/pyramid.py\", line 12, in <module>\n    main()\n    ~~~~^^\n" +
		"  File \"/runtime/scripts/pyramid_files.py\", line 7, in load_json\n    return path.read_text()\n" + last + "\n"
}

func refusedReply(text string) string {
	data, _ := json.Marshal(map[string]any{"ok": false, "error": text})
	return string(data)
}

// A query of Core says in two ways that it was refused a file. Only these, and
// only for a path of this project, take a reading away. The same words can
// stand in a plan, a file name or a report, and then they mean nothing.
func TestDenialReportedByCore(t *testing.T) {
	const material = "Cannot inspect local recovery material: "
	for _, layout := range []string{"regular", "linked"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			cfg := disposable(t)
			main := cfg.Root
			if layout == "linked" {
				cfg = linked(t, cfg)
			}
			log := synthetic54(t, cfg)
			r := log.reader()
			at, err := Probe(t.Context(), cfg)
			must(t, err)
			state := filepath.Join(cfg.Root, ".pyramid/state.json")
			denied := func(path string) string { return "[Errno 13] Permission denied: '" + path + "'" }
			for name, test := range map[string]struct {
				code           int
				stdout, stderr string
				want           bool
			}{
				"a file of the project":     {1, "", crash("PermissionError: " + denied(state)), true},
				"the project":               {1, "", crash("PermissionError: " + denied(cfg.Root)), true},
				"not permitted by macOS":    {1, "", crash("PermissionError: [Errno 1] Operation not permitted: '" + state + "'"), true},
				"behind a warning":          {1, "", "warning: slow disk\n" + crash("PermissionError: "+denied(state)), true},
				"before another failure":    {1, "", crash("PermissionError: "+denied(state)) + "\nDuring handling of the above exception, another exception occurred:\n\n" + crash("KeyError: 'plan'"), true},
				"the shared repository":     {1, "", crash("PermissionError: " + denied(filepath.Join(main, ".git/objects"))), true},
				"checkpoints of this plan":  {2, refusedReply(material + denied(filepath.Join(at.Workspace, strings.Repeat("a", 64)+".head"))), "", true},
				"where checkpoints are":     {2, refusedReply(material + denied(cfg.CheckpointDir)), "", true},
				"reported without a phrase": {2, refusedReply(denied(state)), "", true},
				"beside a warning":          {2, refusedReply(material + denied(state)), "warning: slow disk\n", true},
				"a quote in the name":       {1, "", crash(`PermissionError: [Errno 13] Permission denied: "` + cfg.Root + `/.pyramid/events/it's.json"`), true},
				"both quotes in the name":   {1, "", crash(`PermissionError: [Errno 13] Permission denied: '` + cfg.Root + `/.pyramid/events/it\'s "one".json'`), true},
				"a name with escapes":       {1, "", crash(`PermissionError: [Errno 13] Permission denied: '` + cfg.Root + `/.pyramid/events/\n\xe9\u202e\\.json'`), true},

				"success":                       {0, refusedReply(material + denied(state)), crash("PermissionError: " + denied(state)), false},
				"an answer that says ok":        {2, `{"ok":true,"error":"` + denied("/") + `"}`, "", false},
				"no word about success":         {2, `{"error":"` + denied(state) + `"}`, "", false},
				"another reply":                 {2, `{"schema":"pyramid-snapshot-v1","state":"retry","reason":"unavailable","note":"` + denied(state) + `"}`, "", false},
				"an answer beside a crash":      {1, `{"valid":true}`, crash("PermissionError: " + denied(state)), false},
				"two answers":                   {2, refusedReply(denied(state)) + refusedReply(denied(state)), "", false},
				"no such file":                  {1, "", crash("FileNotFoundError: [Errno 2] No such file or directory: '" + state + "'"), false},
				"a directory":                   {1, "", crash("IsADirectoryError: [Errno 21] Is a directory: '" + state + "'"), false},
				"a full disk":                   {1, "", crash("OSError: [Errno 28] No space left on device: '" + state + "'"), false},
				"too many files":                {2, refusedReply(material + "[Errno 24] Too many open files: '" + state + "'"), "", false},
				"without a path":                {1, "", crash("PermissionError: [Errno 13] Permission denied"), false},
				"two paths":                     {1, "", crash("PermissionError: [Errno 13] Permission denied: '" + state + "' -> '" + state + ".new'"), false},
				"another exception":             {1, "", crash("ValueError: " + denied(state)), false},
				"another exception with a name": {1, "", crash("pyramid_errors.PermissionError: " + denied(state)), false},
				"quoted by another exception":   {1, "", crash("ValueError: a report says\n" + crash("PermissionError: "+denied(state))), false},
				"quoted in the source":          {1, "", crash("    raise PermissionError: " + denied(state) + "\nKeyError: 'plan'"), false},
				"words of the plan":             {2, refusedReply("Outcome text: " + denied(state)), "", false},
				"words behind the phrase":       {2, refusedReply(material + "the note says " + denied(state)), "", false},
				"more behind the path":          {2, refusedReply(material + denied(state) + " was the last note"), "", false},
				"a second line":                 {2, refusedReply(material + denied(state) + "\nand so on"), "", false},
				"the bare words":                {1, "", denied(state) + "\n", false},
				"no output":                     {1, "", "", false},
				"the installation":              {1, "", crash("PermissionError: " + denied(filepath.Join(cfg.Runtime, "scripts/pyramid.py"))), false},
				"somebody else's file":          {1, "", crash("PermissionError: " + denied("/private/etc/master.passwd")), false},
				"a neighbour":                   {1, "", crash("PermissionError: " + denied(cfg.Root+"-other/.pyramid/state.json")), false},
				"the directory above":           {1, "", crash("PermissionError: " + denied(filepath.Dir(cfg.Root))), false},
				"a way out of the project":      {1, "", crash("PermissionError: " + denied(cfg.Root+"/../elsewhere")), false},
				"a relative path":               {1, "", crash("PermissionError: " + denied(".pyramid/state.json")), false},
				"an empty path":                 {1, "", crash("PermissionError: " + denied("")), false},
				"another plan's checkpoints":    {2, refusedReply(material + denied(filepath.Join(cfg.CheckpointDir, strings.Repeat("b", 64), strings.Repeat("a", 64)+".head"))), "", false},
				"a broken escape":               {1, "", crash(`PermissionError: [Errno 13] Permission denied: '` + cfg.Root + `\q'`), false},
			} {
				data, err := failing(t.Context(), test.code, test.stdout, test.stderr)
				if (err != nil) != (test.code != 0) {
					t.Fatalf("%s: the test command gave %v", name, err)
				}
				if got := r.denial(data, err); got != test.want {
					t.Errorf("%s: taken for a denial: %v", name, got)
				}
			}
			// Whoever stops a query did not learn anything about the project.
			for _, err := range []error{nil, context.Canceled, context.DeadlineExceeded, ErrLimit, ErrInvalid, os.ErrPermission} {
				if r.denial([]byte(refusedReply(denied(state))), err) {
					t.Errorf("%v: taken for a denial", err)
				}
			}
		})
	}
}

// The words count for every query of a reading, whatever else happens in the
// same moment. All that remains of them is a fixed error.
func TestReportedDenialEndsTheRead(t *testing.T) {
	for name, release := range map[string]func(*testing.T, Config) *trace{"5.3.0": synthetic, "5.4.0": synthetic54, "snapshot": synthetic53s} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := disposable(t)
			log := release(t, cfg)
			meta := filepath.Join(cfg.Root, ".pyramid")
			state, event := filepath.Join(meta, "state.json"), filepath.Join(meta, "events/ev1.json")
			write(t, state, "{}")
			if name == "snapshot" {
				fresh := recordedReplies(t)["pln-01-fresh"]
				publish(t, cfg, fresh.Reply)
				log.respond = func(string) string { return fresh.text() }
				event = filepath.Join(meta, "events/head.json")
			}
			published, err := os.ReadFile(event)
			must(t, err)
			var query, refused string
			var meanwhile func()
			r, err := bind(t.Context(), cfg, func(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
				before := len(log.calls)
				data, err := log.run(ctx, cmd)
				if err != nil || len(log.calls) == before || log.calls[before] != query {
					return data, err
				}
				meanwhile()
				return failing(ctx, 1, "", crash("PermissionError: [Errno 13] Permission denied: '"+refused+"'"))
			})
			must(t, err)
			queries := separate[:4]
			if r.snapshot {
				queries = []string{atomic}
			}
			edits := 0
			for _, query = range queries {
				for what, change := range map[string]string{"nothing else happened": "", "the file was written": state, "an event was written": event} {
					meanwhile = func() {
						if edits++; change != "" {
							write(t, change, fmt.Sprint(edits))
						}
					}
					for _, refused = range []string{state, "/private/etc/master.passwd"} {
						view, err := r.Read(t.Context(), fixedClock)
						if err == nil || errors.Is(err, ErrAccess) != (refused == state) || view.WorktreeID != "" || view.Context.PlanID != "" {
							t.Errorf("%s was refused %s while %s: %v", query, refused, what, err)
						}
						if text := fmt.Sprintf("%v %+v %s", err, err, Diagnosis(err)); strings.Contains(text, refused) || strings.Contains(text, "Errno") || strings.Contains(text, "Traceback") {
							t.Errorf("passed on %q", text)
						}
					}
				}
			}
			query = ""
			write(t, event, string(published))
			log.poll(r, 5)
		})
	}

	// A marker that turns up meanwhile ends the query as well, but only this
	// error takes the earlier reading away.
	cfg := disposable(t)
	synthetic54(t, cfg)
	meta := filepath.Join(cfg.Root, ".pyramid")
	for answer, want := range map[error]error{ErrAccess: ErrAccess, ErrInvalid: ErrChanged, nil: ErrChanged} {
		if _, err := shielded(t.Context(), meta, func(context.Context) ([]byte, error) {
			write(t, filepath.Join(meta, selectionMarker), "{}")
			return []byte("{}"), answer
		}); err != want {
			t.Errorf("%v beside an interruption gave %v", answer, err)
		}
		must(t, os.Remove(filepath.Join(meta, selectionMarker)))
	}
}
