package pyramid

import (
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Core ends a query in one of two ways if the system refuses it a file. The
// exception gets through, or Core reports its text behind a phrase of its own.
// That was measured with every supported release. All the rest of such output
// can quote the project, where the same words prove nothing.
var (
	raised   = regexp.MustCompile(`^(?: .*\n)+PermissionError: (.*)`) // the first exception, behind its stack
	reported = regexp.MustCompile(`^(?:Cannot inspect local recovery material: )?(\[Errno .*)$`)
	refused  = regexp.MustCompile(`^\[Errno (?:1|13)\] [^:'"]+: ('.*'|".*")$`)
)

// denial tells by a failed query that Core could not open something of this
// project. That can be open again by the time that somebody looks, and it can
// have changed as well. Never pass on what the output says.
func (r *Reader) denial(output []byte, err error) bool {
	var failed *exec.ExitError
	if !errors.As(err, &failed) {
		return false
	}
	var reply struct {
		OK    *bool
		Error string
	}
	var said []string
	if _, trace, ok := strings.Cut("\n"+string(failed.Stderr), "\nTraceback (most recent call last):\n"); ok && len(output) == 0 {
		said = raised.FindStringSubmatch(trace)
	} else if decode(output, &reply) == nil && reply.OK != nil && !*reply.OK {
		said = reported.FindStringSubmatch(reply.Error)
	}
	if said == nil {
		return false
	}
	path := refused.FindStringSubmatch(said[1])
	return path != nil && r.owns(unquote(path[1]))
}

// unquote reads a string the way Python prints it. It returns "" if it cannot.
func unquote(text string) string {
	var out strings.Builder
	for quote, rest := text[0], text[1:len(text)-1]; rest != ""; {
		char, _, next, err := strconv.UnquoteChar(rest, quote)
		if err != nil {
			return ""
		}
		out.WriteRune(char) // \xe9 stands for a character there, not for a byte
		rest = next
	}
	return out.String()
}

// owns tells whether a path belongs to this checkout, its repository or the
// checkpoints of its plan.
func (r *Reader) owns(path string) bool {
	own, err := r.workspace(r.bound.plan, r.bound.created)
	return err == nil && (path == r.config.CheckpointDir || slices.ContainsFunc([]string{r.config.Root, r.shared, own}, func(dir string) bool {
		name, err := filepath.Rel(dir, path)
		return err == nil && filepath.IsLocal(name)
	}))
}
