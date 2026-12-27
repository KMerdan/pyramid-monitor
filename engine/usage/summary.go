package usage

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const unclassified = "unclassified"

var phases = [...]string{"plan", "execute", "test", "audit", "advise"}

func phase(s string) string {
	for _, p := range phases {
		if s == p {
			return p
		}
	}
	return unclassified
}

func role(s string) string {
	switch s {
	case "planner", "executor", "tester", "auditor", "advisor", "plan", "execute", "check", "advise":
		return s
	}
	return unclassified
}

func sessionLabel(e Evidence) string {
	if e.Session == "" {
		return unclassified
	}
	sum := sha256.Sum256([]byte(e.WorktreeID + "\x00" + e.Session))
	return "session-" + hex.EncodeToString(sum[:12])
}

// Never copy an adapter-provided string into a public dimension.
func source(e Evidence) string {
	switch e.Kind {
	case Request, Turn:
		switch e.Source {
		case "codex", "claude", "opencode":
			return e.Source
		}
		return "host"
	default:
		return "pyramid." + string(e.Kind)
	}
}

func worse(a, b string) string {
	if a == "stale" || b == "stale" {
		return "stale"
	}
	if a == "current" && b == "current" {
		return "current"
	}
	return "unknown"
}

// Keep distinct counts local to each projection. A turn spanning two
// sessions contributes one turn overall and one in each session.
type bucket struct {
	Summary
	turns, tasks, attempts map[string]bool
	coverage               map[unit]bool
	partial                bool
}

type unit struct {
	attempt, turn, phase string
}

func distinct(set *map[string]bool, key string) {
	if key == "" {
		return
	}
	if *set == nil {
		*set = make(map[string]bool)
	}
	(*set)[key] = true
}

func add(n **int64, value int64) {
	if *n == nil {
		*n = new(int64)
	}
	**n += value
}

func (b *bucket) amount(target **int64, c Count, name string) {
	if c.Known {
		add(target, c.Value)
		return
	}
	b.missing(name)
}

func (b *bucket) missing(name string) {
	if b.Missing == nil {
		b.Missing = make(map[string]int64)
	}
	b.Missing[name]++
}

func (b *bucket) record(e Evidence, reason string) {
	if b.Freshness == "" {
		b.Freshness = e.Freshness
	} else {
		b.Freshness = worse(b.Freshness, e.Freshness)
	}
	distinct(&b.tasks, e.Task)
	distinct(&b.attempts, e.Attempt)
	if reason != "" && reason != "no_identity" && reason != "no_phase" {
		b.partial = true
	}
	if e.Kind != Document {
		// Only the same attempt or turn in the same phase can establish
		// coverage for an estimate, receipt or launch.
		if e.Attempt != "" || e.TurnID != "" {
			if b.coverage == nil {
				b.coverage = make(map[unit]bool)
			}
			key := unit{attempt: e.Attempt, phase: e.Phase}
			if e.Attempt == "" {
				key.turn = e.TurnID
			}
			b.coverage[key] = b.coverage[key] || e.Kind == Request && e.Input.Known && e.Output.Known
		} else if e.Kind != Request {
			b.partial = true
		}
	}
	switch e.Kind {
	case Request:
		b.Requests++
		distinct(&b.turns, e.TurnID)
		b.amount(&b.Input, e.Input, "input")
		b.amount(&b.Output, e.Output, "output")
		b.amount(&b.CachedInput, e.CachedInput, "cached_input")
		b.amount(&b.ReasoningOutput, e.ReasoningOutput, "reasoning_output")
		retry := Count{Known: e.Number > 0}
		if e.Number > 1 {
			retry.Value = 1
		}
		b.amount(&b.Retries, retry, "retry")
		if e.Input.Known && e.Output.Known {
			add(&b.Measured, e.Input.Value+e.Output.Value)
		} else {
			b.partial = true
		}
	case Receipt:
		b.Receipts++
	case Estimate:
		b.amount(&b.Estimated, e.Tokens, "estimate")
		if e.PartialEstimate && e.Tokens.Known {
			b.missing("estimate")
		}
	case Document:
		b.amount(&b.DocumentTokens, e.Tokens, "document")
	}
}

func (b *bucket) summary() Summary {
	s := b.Summary
	s.Turns, s.Tasks, s.Attempts = int64(len(b.turns)), int64(len(b.tasks)), int64(len(b.attempts))
	if s.Freshness == "" {
		s.Freshness = "unknown"
	}
	s.Coverage = "unavailable"
	if s.Measured != nil {
		s.Coverage = "known"
		if b.partial {
			s.Coverage = "partial"
		}
		for _, covered := range b.coverage {
			if !covered {
				s.Coverage = "partial"
				break
			}
		}
	}
	return s
}

type dimension map[string]*bucket

func (d dimension) get(name string) *bucket {
	if d[name] == nil {
		d[name] = new(bucket)
	}
	return d[name]
}

func (d dimension) summaries() map[string]Summary {
	out := make(map[string]Summary, len(d))
	for name, b := range d {
		out[name] = b.summary()
	}
	return out
}

// ModelKey is a private comparison key, distinct from the public family.
func ModelKey(model string) string {
	if model == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(model))
	return hex.EncodeToString(sum[:])
}

// ModelGroup is deliberately finite. A user-defined model or endpoint name
// must never become a client metric, identifier or label.
func ModelGroup(name string) string {
	name = strings.ToLower(name)
	for _, family := range []string{"claude-opus", "claude-sonnet", "claude-haiku", "gpt-5", "gpt-4", "gemini", "deepseek", "qwen"} {
		if name == family || strings.HasPrefix(name, family+"-") || strings.HasPrefix(name, family+".") {
			if family == "gpt-5" && strings.Contains(name, "codex") {
				return "gpt-5-codex"
			}
			return family
		}
	}
	if name == "" || name == "unknown" {
		return "unknown"
	}
	return "other"
}
