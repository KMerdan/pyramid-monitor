package pyramid

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Core does not always say that the system refused it a file. It calls one
// missing if it may not look into the directory, which depends on the version
// of Python, and a snapshot only says that something was unavailable. These are
// the exact words for every file that a supported release misses in this way,
// measured with Python 3.10 to 3.15. All other failures mean what they say.
var missing = []struct {
	words *regexp.Regexp
	file  string // below .pyramid
}{
	{regexp.MustCompile(`^(?:task\.paused event references missing handoff|[A-Z][A-Z0-9-]*: missing active handoff file for) (HANDOFF-[A-Z0-9-]+)$`), "handoffs/$1.json"},
	{regexp.MustCompile(`^head event is missing: (EVENT-[A-Z0-9-]+)$`), "events/$1.json"},
	{regexp.MustCompile(`^history record is missing: ([A-Z0-9][A-Z0-9-]*)$`), "history/records/$1.json"},
	{regexp.MustCompile(`^\.pyramid/history exists without history/head\.json$`), "history/head.json"},
}

// invalid stands before the list of errors if Core refuses the whole project.
var invalid = regexp.MustCompile(`^(?:Cannot inspect local recovery material: )?Project validation failed:\n- `)

// opened fits the files that a query opens in a directory of theirs. Reports can
// have any name, since other files say which ones count.
var opened = regexp.MustCompile(`\.json$|^HANDOFF-[A-Z0-9-]+\.md$`)

// sources notes the versions of what a query opens below .pyramid. A file that
// is missing or out of reach has none.
func (cfg Config) sources() map[string]stamp {
	meta := filepath.Join(cfg.Root, ".pyramid")
	all := map[string]stamp{}
	note := func(path string) {
		if info, err := os.Lstat(path); err == nil {
			all[path] = version(info)
		}
	}
	note(filepath.Join(meta, "lock"))
	note(filepath.Join(meta, "history")) // nothing opens the index there
	for _, name := range append([]string{"reports/proof-artifacts"}, needed...) {
		note(filepath.Join(meta, name))
		for _, path := range inside(filepath.Join(meta, name)) {
			if strings.HasPrefix(name, "reports") || opened.MatchString(filepath.Base(path)) {
				note(path)
			}
		}
	}
	return all
}

// doubt returns ErrUnsure if a query failed over something that is there and
// that changed while the query ran. A denial that is over by now looks like
// that. So does a program that writes without Core's lock, and nothing tells
// the two apart. A change by Core itself is an ordinary one. None can happen as
// long as this process shares the lock. A file that is gone is missing, and
// the reply says so rightly.
func (r *Reader) doubt(ctx context.Context, output []byte, err error, before map[string]stamp, shared bool) error {
	var failed *exec.ExitError
	var reply struct {
		observation
		OK, Valid *bool
		Error     string
		Errors    []string
	}
	if !errors.As(err, &failed) || decode(output, &reply) != nil {
		return nil
	}
	meta := filepath.Join(r.config.Root, ".pyramid")
	snapshot := reply.unavailable(failed.ExitCode())
	errs := reply.Errors // of validate
	if list := invalid.FindString(reply.Error); list != "" && reply.OK != nil && !*reply.OK {
		errs = strings.Split(reply.Error[len(list):], "\n- ")
	} else if reply.Valid == nil || *reply.Valid {
		errs = nil
	}
	var files []string
	for _, text := range errs {
		for _, known := range missing {
			if known.words.MatchString(text) {
				files = append(files, filepath.Join(meta, known.words.ReplaceAllString(text, known.file)))
			}
		}
	}
	if !snapshot && files == nil {
		return nil
	}
	if !shared {
		// A Core command creates the lock if there is none and holds it for as
		// long as it writes. In the end it publishes another head.
		lock, err := share(ctx, meta)
		if errors.Is(err, ErrBusy) {
			return nil
		}
		defer lock.Close()
	}
	after := r.config.sources()
	changed := func(path string) bool { return before[path] != after[path] }
	if !shared && changed(filepath.Join(meta, "lock")) || !(shared && snapshot) && changed(filepath.Join(meta, "head.json")) {
		return nil
	}
	if snapshot && !maps.Equal(before, after) {
		return ErrUnsure
	}
	for _, path := range files {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrPermission) {
			return ErrAccess
		} else if err != nil {
			continue
		}
		for ; path != meta; path = filepath.Dir(path) {
			if changed(path) {
				return ErrUnsure
			}
		}
	}
	return nil
}
