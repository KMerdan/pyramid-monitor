// Package service serves local Monitor v1 sessions over a per-user Unix socket.
package service

import (
	"context"
	"regexp"
	"time"
	_ "time/tzdata"

	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/protocol/insights"
	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

// Source returns immutable snapshots from an already approved registration.
// Subscribe atomically compares the cursor and attaches to later publications.
// Return store.ErrCursor on expiry. Coalesce hints in one slot, close the
// channel on reset, and release all resources when the caller invokes stop.
// The context bounds setup only. The subscription outlives that context.
type Source interface {
	Snapshot(context.Context, *store.Registration) (Snapshot, error)
	Subscribe(context.Context, *store.Registration, string) (changes <-chan struct{}, stop func(), err error)
}

// Reporter is optional. The service only advertises it when implemented.
type Reporter interface {
	Report(context.Context, *store.Registration, time.Time, Window) (Snapshot, error)
}

// Inspector accepts a selection in this worktree and publication only.
type Inspector interface {
	Inspect(context.Context, *store.Registration, string, string) (plan.Inspection, error)
}

type Window struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	TimeZone string `json:"time_zone"`
}

var (
	key  = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)
	zone = regexp.MustCompile(`^[A-Za-z0-9_+-]+(/[A-Za-z0-9_+-]+)*$`)
)

// Bounds resolves an inclusive start and exclusive end in local civil time.
func (w Window) Bounds() (time.Time, time.Time, bool) {
	if len(w.TimeZone) > 96 || !zone.MatchString(w.TimeZone) || w.TimeZone == "Local" {
		return time.Time{}, time.Time{}, false
	}
	loc, err := time.LoadLocation(w.TimeZone)
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	start, e1 := time.ParseInLocation(time.DateOnly, w.Start, loc)
	end, e2 := time.ParseInLocation(time.DateOnly, w.End, loc)
	return start, end, e1 == nil && e2 == nil && start.Before(end) &&
		start.Format(time.DateOnly) == w.Start && end.Format(time.DateOnly) == w.End
}

// RecoveryRequired says that Pyramid Task left a change unfinished and only
// its owner can complete it. It explains a stale view and never appears on a
// current one. Clients may show it but must not offer to repair anything.
const RecoveryRequired = "core.recovery_required"

type Snapshot struct {
	// A transport must negotiate display fields. Never serialize implicitly.
	Measurements *plan.Measurements `json:"-"`
	Panel        *plan.Details      `json:"-"`
	Insights     *insights.Details  `json:"insights,omitempty"`
	Cursor       string             `json:"cursor"`
	AsOf         time.Time          `json:"as_of"`
	Freshness    string             `json:"freshness"`
	Metrics      map[string]Metric  `json:"metrics"`
	Extensions   map[string]bool    `json:"extensions,omitempty"`
}

type Metric struct {
	State  string  `json:"state"`
	Value  *uint64 `json:"value"`
	Reason string  `json:"reason,omitempty"`
}

func (m Metric) valid() bool {
	if m.Value != nil && *m.Value > (1<<53)-1 {
		return false
	}
	if m.State == "known" {
		return m.Value != nil && m.Reason == ""
	}
	switch m.Reason {
	case "unsupported", "not_collected", "no_evidence", "ambiguous", "incomplete", "conflict":
		return m.State == "partial" && m.Value != nil || m.State == "unavailable" && m.Value == nil
	}
	return false
}

func (s Snapshot) valid() bool {
	if !key.MatchString(s.Cursor) || s.AsOf.IsZero() || s.AsOf.Year() < 0 || s.AsOf.Year() > 9999 ||
		len(s.Metrics) < 1 || len(s.Metrics) > 128 {
		return false
	}
	if s.Freshness != "current" && s.Freshness != "stale" && s.Freshness != "unknown" {
		return false
	}
	if s.Insights != nil && (s.Freshness != "current" || !s.Insights.Valid()) {
		return false
	}
	if len(s.Extensions) > 16 || s.Extensions[RecoveryRequired] && s.Freshness != "stale" {
		return false
	}
	for name := range s.Extensions {
		if !key.MatchString(name) {
			return false
		}
	}
	for name, m := range s.Metrics {
		if !key.MatchString(name) || !m.valid() {
			return false
		}
	}
	return true
}
