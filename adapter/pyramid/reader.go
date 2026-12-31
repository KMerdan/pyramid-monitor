// Package pyramid reads a single authorized local Pyramid Task worktree with a
// trusted 5.3.0 or 5.4.0 installation. It never discovers installations,
// worktrees or user profiles, and never lets a read repair a project.
package pyramid

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"time"
)

// Config must come from the trusted registration, never a project file.
// CheckpointDir is the private base passed to Core, even if it does not exist yet.
// ActivityDir is Core's private usage directory. Without it recorded model
// requests stay unknown.
type Config struct {
	CollectUsage  bool
	Panel         bool
	WorktreeID    string
	Root          string
	Python        string
	Runtime       string
	CheckpointDir string
	ActivityDir   string
}

var (
	ErrScope   = errors.New("invalid worktree or redirected metadata")
	ErrRuntime = errors.New("trusted Pyramid runtime unavailable")
	ErrChanged = errors.New("Pyramid read invalidated")
	ErrInvalid = errors.New("invalid or unsupported Pyramid publication")
	ErrLimit   = errors.New("Pyramid read exceeds limit")
	// ErrAccess is the ErrScope of a project that this user may not read at
	// the moment. Nothing read earlier can be confirmed then.
	ErrAccess = fmt.Errorf("%w, permission denied", ErrScope)
	// ErrUnsure means that Core could not read something that was there and
	// that changed at the same time. Access can have been denied until then,
	// but nobody said so. Nothing read earlier can be confirmed either.
	ErrUnsure = errors.New("Pyramid project changed while Core could not read it")
)

const (
	readTimeout  = 20 * time.Second
	queryTimeout = 6 * time.Second
	// A snapshot replaces four queries and evaluates the sources twice.
	snapshotTimeout = 2 * queryTimeout
	// A busy computer passes on the last output of a command well after its
	// end. Only a process that it left behind can hold the pipe any longer.
	outputDelay = 2 * time.Second
	maxOutput   = 1 << 20
)

// Reader is immutable and safe for concurrent use. Cancel a registration's
// context on revocation and discard results from a retired registration.
type Reader struct {
	config Config
	bound  binding
	repository
	abilities
	run func(context.Context, *exec.Cmd) ([]byte, error)
}

// Bind pins the working directory, Git worktree and branch, installation and
// plan generation. It does not persist a registration or grant access.
func Bind(ctx context.Context, cfg Config) (*Reader, error) {
	return bind(ctx, cfg, execute)
}

func bind(ctx context.Context, cfg Config, run func(context.Context, *exec.Cmd) ([]byte, error)) (*Reader, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	if !key.MatchString(cfg.WorktreeID) || !canonical(cfg.Root) || !external(cfg.Root, cfg.CheckpointDir) ||
		cfg.ActivityDir != "" && !external(cfg.Root, cfg.ActivityDir) {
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
		return nil, cfg.reason(err, Revision{build: state.build}.locks())
	}
	r.bound, r.repository = state.binding, state.repository
	r.abilities, err = r.probe(ctx, state.build)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// Read returns a complete view or a zero Snapshot. Supply the observation
// clock explicitly so replay is deterministic. A new graph publication is
// allowed between reads, never within one read.
func (r *Reader) Read(ctx context.Context, observedAt time.Time) (Snapshot, error) {
	return r.Refresh(ctx, observedAt, Snapshot{}, false)
}

// Refresh reads like Read after an earlier view of the same registration. If
// the caller found the publication and its events unchanged since then, their
// history is kept instead of being read again. Current state is always read.
func (r *Reader) Refresh(ctx context.Context, observedAt time.Time, earlier Snapshot, unchanged bool) (Snapshot, error) {
	view, err := r.refresh(ctx, observedAt, earlier, unchanged)
	return view, r.config.reason(err, r.repairs || r.snapshot)
}

func (r *Reader) refresh(ctx context.Context, observedAt time.Time, earlier Snapshot, unchanged bool) (Snapshot, error) {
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
	var view Snapshot
	refused := start.build
	if old := earlier.Context; !r.snapshot || earlier.refused == refused && old.PlanID == start.context.PlanID && old.PlanRevision == start.context.PlanRevision {
		err = errRefused
	} else {
		view, err = r.observe(ctx, start, check)
	}
	if errors.Is(err, errRefused) {
		view, err = project(start.context, query)
		view.refused = refused
		if r.config.ActivityDir != "" {
			view.Activity = &Activity{Status: "unsupported"}
		}
	}
	if err != nil {
		return Snapshot{}, err
	}
	view.WorktreeID = r.config.WorktreeID
	view.Revision = revisionOf(start)
	if view.Progress != nil {
		if err := r.criteria(&view); err != nil {
			return Snapshot{}, err
		}
	}
	if unchanged && earlier.WorktreeID == view.WorktreeID && earlier.Context == view.Context {
		view.Observations, view.Usage = earlier.Observations, earlier.Usage
	} else {
		var replaced []routingPolicy
		view.Observations, replaced, err = r.events(ctx, start, observedAt.UTC())
		if err != nil {
			return Snapshot{}, err
		}
		if r.config.CollectUsage {
			view.Usage, err = r.usage(ctx, start, observedAt.UTC(), replaced...)
			if err != nil {
				return Snapshot{}, err
			}
		}
	}
	view.Tests = view.currentTests()
	if view.Panel != nil {
		view.completePanel()
		if view.Panel != nil {
			view.Measurements, view.MeasurementIssue = r.measurements(&view, observedAt)
		}
		view.reader = r
		view.published = start
	}
	if err := check(); err != nil {
		return Snapshot{}, err
	}
	return view, nil
}

func (r *Reader) query(ctx context.Context, flags ...string) ([]byte, error) {
	action, limit, shared := "inspect", queryTimeout, r.repairs
	if len(flags) == 0 {
		action = "validate"
	} else if flags[0] == "--snapshot" {
		// It fails if a Core command writes meanwhile, and does not say so.
		limit, shared = snapshotTimeout, true
	}
	args := append([]string{action, "--project", r.config.Root}, flags...)
	run := func(ctx context.Context) ([]byte, error) {
		before := r.config.sources()
		data, err := r.python(ctx, limit, append(args, "--json")...)
		if r.denial(data, err) {
			return nil, ErrAccess
		}
		if doubt := r.doubt(ctx, data, err, before, shared); doubt != nil {
			return nil, doubt
		}
		return data, err
	}
	if shared {
		data, err := shielded(ctx, filepath.Join(r.config.Root, ".pyramid"), run)
		if r.repairs || !errors.Is(err, ErrUnlocked) {
			return data, err
		}
		shared = false // there is no lock before the first change of a copy
	}
	return run(ctx)
}

func (r *Reader) invoke(ctx context.Context, limit time.Duration, dir, program string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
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
	env := []string{
		"PATH=/usr/bin:/bin", "LANG=C", "HOME=" + r.config.Runtime,
		"GIT_OPTIONAL_LOCKS=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(r.config.Root), "GIT_NO_LAZY_FETCH=1",
		"PYRAMID_USAGE=off", "PYRAMID_CHECKPOINT_DIR=" + r.config.CheckpointDir,
	}
	if r.config.ActivityDir != "" {
		env = append(env, "PYRAMID_USAGE_DIR="+r.config.ActivityDir)
	}
	return env
}

type limitedOutput struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.buf.Len() {
		w.exceeded = true
		return 0, ErrLimit
	}
	return w.buf.Write(p)
}

// execute returns the output of a failed command as well, and keeps what it
// wrote to standard error with the exit code. Only a caller that knows the
// command's own failure replies may look at either.
func execute(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	return capture(ctx, cmd, maxOutput, &limitedOutput{})
}

func capture(ctx context.Context, cmd *exec.Cmd, limit int, stderr *limitedOutput) ([]byte, error) {
	cmd.WaitDelay = outputDelay
	stdout := limitedOutput{limit: limit}
	stderr.limit = maxOutput
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	err := cmd.Run()
	if stdout.exceeded || stderr.exceeded {
		return nil, ErrLimit
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil, context.DeadlineExceeded // the command went well, its output is late
	}
	if err != nil {
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			failed.Stderr = stderr.buf.Bytes() // no message includes it
		}
		return stdout.buf.Bytes(), fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return stdout.buf.Bytes(), nil
}
