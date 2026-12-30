package refresh

import (
	"slices"
	"time"
)

// Keep a small priority set of OS hints. A full scan still covers larger
// trees, missing directories, setup races, dropped hints and watch limits.
const maxTargets = 32

type target struct {
	path     string
	dev, ino uint64
}

type watchRequest struct {
	paths []target
	ready chan struct{}
}

func (h *Binding[T]) listen() {
	reconcile := time.NewTicker(h.s.cfg.Interval)
	defer reconcile.Stop()
	var tick <-chan time.Time
	if !h.s.cfg.PollOnly {
		// Drain bursts together. A nonblocking drain also makes cancellation
		// independent of whether the next OS event ever arrives.
		pulse := time.NewTicker(100 * time.Millisecond)
		defer pulse.Stop()
		tick = pulse.C
	}
	var current []target
	var w *watcher
	defer func() {
		if w != nil {
			w.close()
		}
	}()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-h.reg.Done():
			h.Close()
			return
		case <-reconcile.C:
			h.Hint()
		case update := <-h.targets:
			if w == nil || !slices.Equal(current, update.paths) {
				if w != nil {
					w.close()
				}
				current, w = update.paths, watch(update.paths)
			}
			close(update.ready)
		case <-tick:
			// Somebody may just have been denied, for example another client.
			h.s.mu.Lock()
			h.renew()
			h.s.mu.Unlock()
			if w != nil && w.dirty() {
				// Errors and overflow have the same meaning as a real event.
				// Reopen against the next inventory, even if a path was reused.
				w.close()
				w = nil
				h.Hint()
			}
		}
	}
}
