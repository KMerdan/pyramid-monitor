// Package ci analyzes normalized CI observations. No XML, checkout, service,
// installation or host environment is needed for the projection.
package ci

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/KMerdan/pyramid-monitor/engine"
)

const (
	MaxCases   = 16384
	MaxReports = 128
	maxHistory = 65536
)

var (
	ErrInvalid  = errors.New("invalid CI report or scope")
	ErrConflict = errors.New("conflicting CI attempt")
	ErrLimit    = errors.New("CI history limit exceeded")
	key         = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)
)

// Scope is supplied by an authorized importer. A report is one complete
// attempt. ObservedAt can change when that same report is read again.
type Scope struct {
	Worktree, Run, Attempt string
	At, ObservedAt         time.Time
}

func (s Scope) Valid() bool {
	return key.MatchString(s.Worktree) && key.MatchString(s.Run) && key.MatchString(s.Attempt) &&
		!s.At.IsZero() && s.At.UTC().Year() > 0 && s.ObservedAt.UTC().Year() <= 9999 && !s.ObservedAt.Before(s.At)
}

type Provenance struct {
	Adapter string `json:"adapter"`
	Basis   string `json:"basis"`
	Attempt string `json:"attempt_id"`
	Run     string `json:"evidence_id"`
}
type Data struct {
	Subject string `json:"subject"`
	Phase   string `json:"phase"`
	Outcome string `json:"outcome"`
}
type Observation struct {
	Schema     string     `json:"schema"`
	Worktree   string     `json:"worktree_id"`
	Source     string     `json:"source"`
	ID         string     `json:"id"`
	Type       string     `json:"type"`
	At         time.Time  `json:"time"`
	ObservedAt time.Time  `json:"observed_at"`
	Provenance Provenance `json:"provenance"`
	Freshness  string     `json:"freshness"`
	Data       Data       `json:"data"`
}

func digest(parts ...string) string {
	data, _ := json.Marshal(parts)
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func (s Scope) attempt() string { return digest(s.Worktree, s.Run, s.Attempt) }
func (s Scope) run() string     { return digest(s.Worktree, s.Run) }

// Case discards the name after computing an opaque, worktree-local key.
// A failed and a passing result for one case still have the same identity.
func (s Scope) Case(name []string, outcome string) Observation {
	subject := digest(append([]string{s.Worktree}, name...)...)
	return s.record(subject, outcome)
}
func (s Scope) record(subject, outcome string) Observation {
	return Observation{
		Schema: "monitor-observation-v1", Worktree: s.Worktree, Source: "ci.junit", ID: digest(s.attempt(), subject), Type: "ci.test.finished",
		At: s.At.UTC(), ObservedAt: s.ObservedAt.UTC(), Provenance: Provenance{"junit", "published", s.attempt(), s.run()}, Freshness: "current",
		Data: Data{subject, "test", outcome},
	}
}

type Counts struct {
	Tests   int `json:"tests"`
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
}
type Attempt struct {
	Run     string    `json:"run"`
	Attempt string    `json:"attempt"`
	Time    time.Time `json:"time"`
	Counts
	FailureDelta *int `json:"failure_delta"`
}
type Report struct {
	Worktree     string            `json:"worktree_id"`
	Totals       Counts            `json:"latest_per_run"`
	History      []Attempt         `json:"history"`
	Observations int               `json:"observations"`
	Replays      int               `json:"replays"`
	Unavailable  map[string]string `json:"unavailable"`
}

type batch struct {
	attempt   Attempt
	rows      []engine.Observation
	signature string
	replays   int
}
type History struct {
	worktree string
	attempts map[string]batch
	count    int
}

func New(worktree string) (*History, error) {
	if !key.MatchString(worktree) {
		return nil, ErrInvalid
	}
	return &History{worktree: worktree, attempts: map[string]batch{}}, nil
}

// Add validates the entire report before changing this single-writer history.
// Changed case membership under the same attempt is a conflict, even for
// an empty suite. Reordering XML nodes never creates an attempt.
func (h *History) Add(s Scope, rows []Observation) error {
	if !s.Valid() || s.Worktree != h.worktree {
		return ErrInvalid
	}
	if len(rows) > MaxCases {
		return ErrLimit
	}
	a := Attempt{Run: s.run(), Attempt: s.attempt(), Time: s.At.UTC()}
	seen := map[string]bool{}
	members := make([]string, 0, len(rows))
	events := make([]engine.Observation, 0, len(rows))
	for _, r := range rows {
		if len(r.Data.Subject) != 64 || r != s.record(r.Data.Subject, r.Data.Outcome) || seen[r.ID] {
			return ErrInvalid
		}
		if _, err := hex.DecodeString(r.Data.Subject); err != nil {
			return ErrInvalid
		}
		seen[r.ID] = true
		switch r.Data.Outcome {
		case "passed":
			a.Passed++
		case "failed":
			a.Failed++
		case "skipped":
			a.Skipped++
		default:
			return ErrInvalid
		}
		a.Tests++
		members = append(members, r.ID+"."+r.Data.Outcome)
		events = append(events, engine.Observation{Source: r.Source, ID: r.ID, Type: r.Type, Time: r.At})
	}
	slices.Sort(members)
	signature := digest(members...)
	if prior, ok := h.attempts[a.Attempt]; ok {
		if prior.signature != signature || !prior.attempt.Time.Equal(a.Time) {
			return ErrConflict
		}
		prior.replays++
		h.attempts[a.Attempt] = prior
		return nil
	}
	for _, prior := range h.attempts {
		if prior.attempt.Run == a.Run && prior.attempt.Time.Equal(a.Time) {
			return ErrConflict
		}
	}
	if len(h.attempts) >= MaxReports || h.count+len(rows) > maxHistory {
		return ErrLimit
	}
	h.attempts[a.Attempt] = batch{attempt: a, rows: events, signature: signature}
	h.count += len(rows)
	return nil
}

func (h *History) Analyze(w engine.Window) (Report, error) {
	input := engine.Input{Schema: engine.InputSchema, WorktreeID: h.worktree, Observations: make([]engine.Observation, 0, h.count)}
	for _, a := range h.attempts {
		input.Observations = append(input.Observations, a.rows...)
	}
	result, err := engine.Analyze(input, w)
	if err != nil {
		return Report{}, err
	}
	report := Report{Worktree: h.worktree, Observations: result.EventCount, History: []Attempt{},
		Unavailable: map[string]string{"workflow": "unsupported", "agent": "unsupported", "gate": "unsupported", "tokens": "unsupported"}}
	for _, b := range h.attempts {
		t := b.attempt.Time
		if !t.Before(result.Start) && t.Before(result.End) && !t.After(result.AsOf) {
			report.History = append(report.History, b.attempt)
			report.Replays += b.replays
		}
	}
	slices.SortFunc(report.History, func(a, b Attempt) int {
		if c := a.Time.Compare(b.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Attempt, b.Attempt)
	})
	// Tied attempts for one run have no authoritative ordering.
	latest := map[string]Attempt{}
	for i, a := range report.History {
		if prev, ok := latest[a.Run]; ok {
			if a.Time.Equal(prev.Time) {
				return Report{}, ErrConflict
			}
			delta := a.Failed - prev.Failed
			report.History[i].FailureDelta = &delta
		}
		latest[a.Run] = a
	}
	for _, a := range latest {
		report.Totals.Tests += a.Tests
		report.Totals.Passed += a.Passed
		report.Totals.Failed += a.Failed
		report.Totals.Skipped += a.Skipped
	}
	return report, nil
}
