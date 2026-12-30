package pyramid

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

var (
	ErrBusy     = errors.New("Pyramid project is being changed")
	ErrUnlocked = errors.New("Pyramid project has no lock file, its next change creates one")
	// ErrRecovery reports a change that was cut short. Only Pyramid Task may
	// finish or undo it. This package never does, on purpose or by accident.
	ErrRecovery = errors.New("interrupted Pyramid change")

	errModels  = fmt.Errorf("%w, run Pyramid Task validate to finish the model change", ErrRecovery)
	errStorage = fmt.Errorf("%w, run Pyramid Task storage recover", ErrRecovery)
	errHistory = fmt.Errorf("%w, run Pyramid Task history --repair", ErrRecovery)
)

const (
	lockRetries = 3
	lockPause   = 50 * time.Millisecond
)

// Core writes and removes these files under its exclusive project lock. From
// 5.4 validate and inspect also finish the first kind when they come across it.
var unfinished = []struct {
	path string
	err  error
}{
	{"model-runs/reselection.pending.json", errModels},
	{"local-v1/switch.json", errStorage},
	{"history/transaction.json", errHistory},
}

// marked reads no content. A damaged marker is unfinished too, and one that
// cannot be looked up is not known to be absent.
func marked(meta string) error {
	for _, marker := range unfinished {
		_, err := os.Lstat(filepath.Join(meta, marker.path))
		if err == nil {
			return marker.err
		}
		if !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR) {
			return refusal(err)
		}
	}
	return nil
}

// share joins the project's readers. It never creates the file, since that is
// a write, and never queues behind a writer. Closing the file leaves again.
func share(ctx context.Context, meta string) (*os.File, error) {
	path := filepath.Join(meta, "lock")
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil, ErrUnlocked
	}
	f, info, err := open(path, false)
	if err != nil {
		return nil, err
	}
	for try := 0; ; try++ {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			// Without working locks a repairing read cannot be prevented.
			err = ErrScope
		} else if try == lockRetries {
			err = ErrBusy
		} else {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(lockPause):
				continue
			}
		}
		f.Close()
		return nil, err
	}
	if now, err := os.Lstat(path); err != nil || !os.SameFile(now, info) {
		f.Close()
		return nil, ErrChanged
	}
	return f, nil
}

// interrupted tells a change that was cut short from one still being written.
func interrupted(ctx context.Context, meta string) error {
	if err := marked(meta); err == nil || !errors.Is(err, ErrRecovery) {
		return err
	}
	lock, err := share(ctx, meta)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := marked(meta); err != nil {
		return err
	}
	return ErrChanged
}

// shielded runs one query that would repair an interrupted change. Repairs
// need the exclusive lock, so none can start while this process shares it.
// run must return only after its child has exited. Never hand the lock to the
// child: it would then wait for itself, even with this process gone.
func shielded(ctx context.Context, meta string, run func(context.Context) ([]byte, error)) ([]byte, error) {
	lock, err := share(ctx, meta)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := marked(meta); err != nil {
		return nil, err
	}
	// Core respects the lock. If a marker still turns up, for example with a
	// restored backup, stop the query instead of letting it wait for us.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	watched := make(chan error, 1)
	go func() {
		tick := time.NewTicker(lockPause)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				watched <- marked(meta)
				return
			case <-tick.C:
				if err := marked(meta); err != nil {
					stop()
					watched <- err
					return
				}
			}
		}
	}()
	data, err := run(ctx)
	stop()
	switch lost := <-watched; {
	case errors.Is(err, ErrAccess) || errors.Is(err, ErrUnsure): // these count whatever else happened
		return nil, err
	case errors.Is(lost, ErrAccess):
		return nil, lost
	case lost != nil:
		return nil, ErrChanged
	}
	return data, err
}

// Diagnosis describes a failed read in fixed words that hold no path, name or
// project content. It is empty for errors from elsewhere.
func Diagnosis(err error) string {
	for _, known := range []error{errModels, errStorage, errHistory, ErrRecovery, ErrBusy, ErrUnlocked, ErrRuntime, ErrAccess, ErrUnsure, ErrScope, ErrChanged, ErrInvalid, ErrLimit} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return ""
}
