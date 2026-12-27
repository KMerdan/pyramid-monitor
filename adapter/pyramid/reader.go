// Package pyramid reads a single authorized local Pyramid Task 5.3.0 worktree.
// It never discovers installations, worktrees or user profiles.
package pyramid

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"time"
)

// Config must come from the trusted registration, never a project file.
// CheckpointDir is the private base passed to Core, even if it does not exist yet.
type Config struct {
	CollectUsage  bool
	WorktreeID    string
	Root          string
	Python        string
	Runtime       string
	CheckpointDir string
}

var (
	ErrScope   = errors.New("invalid worktree or redirected metadata")
	ErrRuntime = errors.New("trusted Pyramid runtime unavailable")
	ErrChanged = errors.New("Pyramid read invalidated")
	ErrInvalid = errors.New("invalid or unsupported Pyramid publication")
	ErrLimit   = errors.New("Pyramid read exceeds limit")
)

const (
	readTimeout  = 20 * time.Second
	queryTimeout = 6 * time.Second
	maxOutput    = 1 << 20
)

// Reader is immutable and safe for concurrent use. Cancel a registration's
// context on revocation and discard results from a retired registration.
type Reader struct {
	config Config
	bound  binding
	run    func(context.Context, *exec.Cmd) ([]byte, error)
}

// Bind pins the working directory, Git worktree and branch, installation and
// plan generation. It does not persist a registration or grant access.
func Bind(ctx context.Context, cfg Config) (*Reader, error) {
	return bind(ctx, cfg, execute)
}

func bind(ctx context.Context, cfg Config, run func(context.Context, *exec.Cmd) ([]byte, error)) (*Reader, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	if !key.MatchString(cfg.WorktreeID) || !canonical(cfg.Root) || !external(cfg.Root, cfg.CheckpointDir) {
		return nil, ErrScope
	}
	if !external(cfg.Root, cfg.Runtime) || !external(cfg.Root, cfg.Python) {
		return nil, ErrRuntime
	}
	// An explicitly selected interpreter such as /opt/homebrew/bin/python3
	// can be a link. Pin its resolved target and use only that path.
	var err error
	cfg.Python, err = filepath.EvalSymlinks(cfg.Python)
	if err != nil || !external(cfg.Root, cfg.Python) {
		return nil, ErrRuntime
	}
	r := &Reader{config: cfg, run: run}
	state, err := r.inspect(ctx)
	if err != nil {
		return nil, err
	}
	r.bound = state.binding
	return r, nil
}

// Read returns a complete view or a zero Snapshot. Supply the observation
// clock explicitly so replay is deterministic. A new graph publication is
// allowed between reads, never within one read.
func (r *Reader) Read(ctx context.Context, observedAt time.Time) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	if observedAt.IsZero() || observedAt.UTC().Year() < 1 || observedAt.UTC().Year() > 9999 {
		return Snapshot{}, ErrInvalid
	}
	start, err := r.inspect(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	if start.binding != r.bound {
		return Snapshot{}, ErrChanged
	}
	check := func() error {
		now, err := r.inspect(ctx)
		if err != nil {
			return err
		}
		if start != now {
			return ErrChanged
		}
		return ctx.Err()
	}
	query := func(dst any, flags ...string) error {
		data, err := r.query(ctx, flags...)
		if err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		return decode(data, dst)
	}
	view, err := project(start.context, query)
	if err != nil {
		return Snapshot{}, err
	}
	view.WorktreeID = r.config.WorktreeID
	if r.config.CollectUsage {
		view.Usage, err = r.usage(ctx, start, observedAt.UTC())
		if err != nil {
			return Snapshot{}, err
		}
	}
	view.Revision = revisionOf(start)
	if view.Progress != nil {
		if err := r.criteria(&view); err != nil {
			return Snapshot{}, err
		}
	}
	view.Observations, err = r.events(ctx, start, observedAt.UTC())
	if err != nil {
		return Snapshot{}, err
	}
	if err := check(); err != nil {
		return Snapshot{}, err
	}
	return view, nil
}

func (r *Reader) query(ctx context.Context, flags ...string) ([]byte, error) {
	cfg := r.config
	action := "inspect"
	if len(flags) == 0 {
		action = "validate"
	}
	args := []string{"-E", "-s", "-S", "-B", filepath.Join(cfg.Runtime, "scripts", "pyramid.py"), action, "--project", cfg.Root}
	args = append(args, flags...)
	return r.invoke(ctx, cfg.Runtime, cfg.Python, append(args, "--json")...)
}

func (r *Reader) invoke(ctx context.Context, dir, program string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = dir, r.env()
	data, err := r.run(ctx, cmd)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return data, err
}

func (r *Reader) env() []string {
	return []string{
		"PATH=/usr/bin:/bin", "LANG=C", "HOME=" + r.config.Runtime,
		"GIT_OPTIONAL_LOCKS=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(r.config.Root), "GIT_NO_LAZY_FETCH=1",
		"PYRAMID_USAGE=off", "PYRAMID_CHECKPOINT_DIR=" + r.config.CheckpointDir,
	}
}

type limitedOutput struct {
	buf      bytes.Buffer
	exceeded bool
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > maxOutput-w.buf.Len() {
		w.exceeded = true
		return 0, ErrLimit
	}
	return w.buf.Write(p)
}

func execute(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	// Limit the wait for inherited pipes after the child exits.
	cmd.WaitDelay = 100 * time.Millisecond
	var stdout, stderr limitedOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if stdout.exceeded || stderr.exceeded {
		return nil, ErrLimit
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, ErrInvalid
	}
	return stdout.buf.Bytes(), nil
}
