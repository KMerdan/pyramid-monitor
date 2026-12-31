package pyramid

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Observation follows protocol/v1/observation.schema.json. Each event keeps
// its own publication identity and source time across repeated polls.
type Observation struct {
	tests      *testEvidence
	Schema     string     `json:"schema"`
	WorktreeID string     `json:"worktree_id"`
	Source     string     `json:"source"`
	ID         string     `json:"id"`
	Type       string     `json:"type"`
	Time       time.Time  `json:"time"`
	ObservedAt time.Time  `json:"observed_at"`
	Freshness  string     `json:"freshness"`
	Provenance Provenance `json:"provenance"`
	Data       Evidence   `json:"data"`
	Pyramid    Context    `json:"pyramid"`
}

type Provenance struct {
	Adapter string `json:"adapter"`
	Basis   string `json:"basis"`
}

type Evidence struct {
	Subject string `json:"subject,omitempty"`
	Phase   string `json:"phase"`
	Outcome string `json:"outcome,omitempty"`
}

// This is the sole fallback for detail missing from the four public queries.
// Only read event envelopes in the current, validated chain. Never infer a
// decision from a gate count, node state, a receipt or a previous pass.
type event struct {
	Schema, ID, At, Type, Node string
	Context
}

const reselected = "plan.models-reselected"

func (e event) evidence() (Evidence, bool) {
	data := Evidence{Subject: e.Node}
	switch e.Type {
	case reselected, "plan.created", "plan.replanned", "plan.archived", "plan.restored", "plan.completed", "task.expanded", "task.amended", "assurance.baseline-assessed", "assurance.impact-updated":
		data.Phase = "plan"
	case "task.taken", "task.reclaimed-expired", "task.paused", "task.resumed", "task.reopened", "task.blocked", "task.at-risk", "task.clear", "task.release":
		data.Phase = "execute"
	case "task.implemented":
		data.Phase, data.Outcome = "execute", "implemented"
	case "audit.pass":
		data.Phase, data.Outcome = "audit", "passed"
	case "audit.fail":
		data.Phase, data.Outcome = "audit", "failed"
	case "audit.pending":
		data.Phase, data.Outcome = "audit", "pending"
	case "coverage.collected":
		// A measurement decides nothing. Its present meaning comes from the
		// runtime, not from this record.
		data.Phase = "test"
	default:
		return Evidence{}, false
	}
	return data, true
}

// events also returns the model selections that later ones replaced. Runs made
// under them keep their own policy, so they stay attributable to this plan.
func (r *Reader) events(ctx context.Context, p publication, observed time.Time) ([]Observation, []routingPolicy, error) {
	dir := filepath.Join(r.config.Root, ".pyramid", "events")
	f, _, err := open(dir, true)
	if err != nil {
		return nil, nil, err
	}
	names, err := f.Readdirnames(maxEntries + 1)
	f.Close()
	if err != nil || len(names) == 0 {
		return nil, nil, ErrInvalid
	}
	if len(names) > maxEntries {
		return nil, nil, ErrLimit
	}
	seen := make(map[int]bool)
	// A nonempty publication with no attributable event kinds provides
	// no usable history. Preserve nil so callers do not infer known zeroes.
	var result []Observation
	var earlier []routingPolicy
	remaining := int64(maxBytes)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		var e event
		raw, _, err := readFile(filepath.Join(dir, name), min(remaining, maxFile))
		if err != nil {
			return nil, nil, err
		}
		remaining -= int64(len(raw))
		if err := decode(raw, &e); err != nil {
			return nil, nil, err
		}
		if e.Schema != "pyramid-event-v1" || !key.MatchString(e.ID) || name != e.ID+".json" || (e.Node != "" && !key.MatchString(e.Node)) {
			return nil, nil, ErrInvalid
		}
		// Pre-context events cannot be attributed safely to this publication.
		if e.ContextID == "" && e.PlanID == "" && e.PlanRevision == 0 && e.GraphVersion < p.context.GraphVersion {
			continue
		}
		if !e.Context.valid() || e.PlanID != p.plan || e.PlanRevision > p.context.PlanRevision || e.GraphVersion > p.context.GraphVersion ||
			seen[e.GraphVersion] || (e.ID == p.event) != (e.GraphVersion == p.context.GraphVersion) || (e.ID == p.event && e.Context != p.context) {
			return nil, nil, ErrChanged
		}
		seen[e.GraphVersion] = true
		data, ok := e.evidence()
		if !ok {
			continue
		}
		if e.Type == reselected {
			var change struct {
				Before struct {
					Policy          string `json:"model_policy_sha256"`
					Host            string
					Roles, Resolved map[string]string
				}
			}
			if json.Unmarshal(raw, &change) != nil {
				return nil, nil, ErrInvalid
			}
			if b := change.Before; checkpointID.MatchString(b.Policy) {
				earlier = append(earlier, routingPolicy{p.plan, b.Policy, b.Host, b.Roles, b.Resolved})
			}
		}
		at, err := time.Parse(time.RFC3339Nano, e.At)
		if err != nil || !strings.HasSuffix(e.At, "Z") {
			return nil, nil, ErrInvalid
		}
		var tests *testEvidence
		if e.Type == "coverage.collected" && r.config.Panel {
			tests = coverageTests(raw)
		}
		result = append(result, Observation{
			tests:  tests,
			Schema: "monitor-observation-v1", WorktreeID: r.config.WorktreeID, Source: "pyramid.core", ID: e.ID,
			Type: "pyramid." + e.Type, Time: at.UTC(), ObservedAt: observed, Freshness: "current",
			Provenance: Provenance{"pyramid", "published"}, Data: data, Pyramid: e.Context,
		})
	}
	if !seen[p.context.GraphVersion] {
		return nil, nil, ErrChanged
	}
	slices.SortFunc(result, func(a, b Observation) int { return a.Pyramid.GraphVersion - b.Pyramid.GraphVersion })
	return result, earlier, nil
}
