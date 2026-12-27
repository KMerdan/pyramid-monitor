// Package engine analyzes normalized observations without reading a clock,
// discovering a host, opening files or calling a source adapter.
package engine

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	InputSchema  = "monitor-analysis-input-v1"
	ResultSchema = "monitor-analysis-result-v1"
)

// Input belongs to one registration. Adapters must verify the binding before
// constructing a batch. A missing observations list differs from an empty one.
type Input struct {
	Schema       string        `json:"schema"`
	WorktreeID   string        `json:"worktree_id"`
	Observations []Observation `json:"observations"`
}

// Observation describes an occurrence, not a request to change a task.
type Observation struct {
	Source string    `json:"source"`
	ID     string    `json:"id"`
	Type   string    `json:"type"`
	Time   time.Time `json:"time"`
}

// Window selects civil dates in Zone. End is exclusive. AsOf is the fixed
// clock supplied by the caller, independently of the calendar interval.
type Window struct {
	Start, End string
	Zone       *time.Location
	AsOf       time.Time
}

type Result struct {
	Schema         string         `json:"schema"`
	WorktreeID     string         `json:"worktree_id"`
	AsOf           time.Time      `json:"as_of"`
	TimeZone       string         `json:"time_zone"`
	Start          time.Time      `json:"start"`
	End            time.Time      `json:"end"`
	EventCount     int            `json:"event_count"`
	CountsByType   map[string]int `json:"counts_by_type"`
	DuplicateCount int            `json:"duplicate_count"`
}

func (w Window) bounds() (time.Time, time.Time, error) {
	if w.Zone == nil || w.Zone == time.Local || w.Zone.String() == "" {
		return time.Time{}, time.Time{}, errors.New("zone must be an explicit time zone")
	}
	if w.AsOf.IsZero() {
		return time.Time{}, time.Time{}, errors.New("as_of is required")
	}
	start, err := time.ParseInLocation(time.DateOnly, w.Start, w.Zone)
	if err != nil || start.Format(time.DateOnly) != w.Start {
		return time.Time{}, time.Time{}, errors.New("start must be a valid YYYY-MM-DD date in zone")
	}
	end, err := time.ParseInLocation(time.DateOnly, w.End, w.Zone)
	if err != nil || end.Format(time.DateOnly) != w.End {
		return time.Time{}, time.Time{}, errors.New("end must be a valid YYYY-MM-DD date in zone")
	}
	if !start.Before(end) {
		return time.Time{}, time.Time{}, errors.New("end must be later than start")
	}
	return start.UTC(), end.UTC(), nil
}

func validKey(s string) bool {
	return len(s) > 0 && len(s) <= 256 && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:-", r))
	}) == -1
}

type identity struct{ source, id string }

// Analyze accepts observations in any order. A conflicting reuse of a
// (source, id) anywhere in the batch invalidates the entire result.
func Analyze(in Input, w Window) (Result, error) {
	if in.Schema != InputSchema {
		return Result{}, errors.New("schema must be " + InputSchema)
	}
	if !validKey(in.WorktreeID) {
		return Result{}, errors.New("worktree_id must be an opaque identifier")
	}
	if in.Observations == nil {
		return Result{}, errors.New("observations must be an array")
	}
	start, end, err := w.bounds()
	if err != nil {
		return Result{}, err
	}
	out := Result{
		Schema: ResultSchema, WorktreeID: in.WorktreeID, AsOf: w.AsOf.UTC(),
		TimeZone: w.Zone.String(), Start: start, End: end, CountsByType: map[string]int{},
	}
	seen := make(map[identity]int)
	for i, event := range in.Observations {
		if !validKey(event.ID) || !validKey(event.Source) || !validKey(event.Type) {
			return Result{}, fmt.Errorf("observations[%d]: source, id and type require non-empty opaque identifiers", i)
		}
		if event.Time.IsZero() {
			return Result{}, fmt.Errorf("observations[%d]: time is required", i)
		}
		key := identity{event.Source, event.ID}
		previous, duplicate := seen[key]
		if duplicate {
			prior := in.Observations[previous]
			if prior.Type != event.Type || !prior.Time.Equal(event.Time) {
				return Result{}, fmt.Errorf("observations[%d]: conflicting replay of observations[%d]", i, previous)
			}
		} else {
			seen[key] = i
		}
		if event.Time.Before(start) || !event.Time.Before(end) || event.Time.After(w.AsOf) {
			continue
		}
		if duplicate {
			out.DuplicateCount++
			continue
		}
		out.CountsByType[event.Type]++
		out.EventCount++
	}
	return out, nil
}
