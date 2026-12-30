package pyramid

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Releases whose replies were checked against this adapter. The number alone
// does not say what a command can do. Development builds keep the previous
// one, so read the abilities from the command's own help.
var releases = []string{"5.3.0", "5.4.0"}

var required = []string{"--project", "--status", "--full", "--continuation", "--parallel-ready", "--max-agents", "--json"}

// build identifies the exact files behind an answer.
type build struct {
	release     string
	interpreter stamp
	scripts     [32]byte
}

type abilities struct {
	complete bool // offers every separate query this adapter sends
	repairs  bool // finishes an interrupted change while reading
	snapshot bool // describes one committed state in a single reply
}

var probed = struct {
	sync.Mutex
	builds map[build]abilities
}{builds: make(map[build]abilities)}

func (r *Reader) probe(ctx context.Context, b build) (abilities, error) {
	probed.Lock()
	found, ok := probed.builds[b]
	probed.Unlock()
	if !ok {
		inspect, err := r.help(ctx, "inspect")
		if err != nil {
			return found, err
		}
		models, err := r.help(ctx, "models")
		if err != nil {
			return found, err
		}
		found.complete = true
		for _, flag := range required {
			found.complete = found.complete && slices.Contains(inspect, flag)
		}
		// Only the released 5.3.0 is known to leave a project alone. A later
		// command under another name must not lose the protection.
		found.repairs = b.release != "5.3.0" || slices.Contains(models, "reselect")
		found.snapshot = slices.Contains(inspect, "--snapshot")
		var now publication
		if err := r.installation(ctx, &now); err != nil {
			return found, err
		}
		if now.build != b {
			return found, ErrChanged
		}
		probed.Lock()
		if len(probed.builds) >= 16 {
			clear(probed.builds)
		}
		probed.builds[b] = found
		probed.Unlock()
	}
	if !found.complete {
		return found, ErrRuntime
	}
	return found, nil
}

// help returns the words of a command's usage text. It opens no project.
func (r *Reader) help(ctx context.Context, command string) ([]string, error) {
	out, err := r.python(ctx, queryTimeout, command, "--help")
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, ErrRuntime
	}
	return strings.FieldsFunc(string(out), func(c rune) bool {
		return c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9')
	}), nil
}

func (r *Reader) python(ctx context.Context, limit time.Duration, args ...string) ([]byte, error) {
	cfg := r.config
	argv := []string{"-E", "-s", "-S", "-B", filepath.Join(cfg.Runtime, "scripts", "pyramid.py")}
	return r.invoke(ctx, limit, cfg.Runtime, cfg.Python, append(argv, args...)...)
}
