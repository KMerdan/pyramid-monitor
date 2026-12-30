package weekly

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"unicode/utf8"

	"github.com/KMerdan/pyramid-monitor/engine/quality"
	"github.com/KMerdan/pyramid-monitor/internal/offline"
	"github.com/KMerdan/pyramid-monitor/internal/store"
)

const InputSchema = "monitor-weekly-input-v1"

var contextID = regexp.MustCompile(`^CTX-[A-F0-9]{32}$`)
var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)

// walk visits a syntax-checked object once. Case folding, duplicate keys and
// silent overwrites are unsafe for scope, source and count fields.
func walk(raw []byte, visit func(string, json.RawMessage) bool) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for d.More() {
		k, err := d.Token()
		var val json.RawMessage
		if err != nil || d.Decode(&val) != nil || string(val) == "null" || !visit(k.(string), val) {
			return false
		}
	}
	return true
}

func fields(raw []byte, required, optional map[string]any) bool {
	return walk(raw, func(k string, val json.RawMessage) bool {
		dst := required[k]
		if dst == nil {
			dst = optional[k]
		}
		delete(required, k)
		delete(optional, k)
		return dst != nil && json.Unmarshal(val, dst) == nil
	}) && len(required) == 0
}

// Decode reads a private, single-registration capture. The required binding
// is supplied separately so a scheduler cannot silently change projects.
func Decode(r io.Reader, id string) (Publication, error) {
	var p Publication
	raw, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if len(raw) > maxBytes {
		return p, ErrLimit
	}
	if err != nil || !identifier.MatchString(id) || !utf8.Valid(raw) || !json.Valid(raw) {
		return p, ErrInput
	}
	var schema string
	var current, roles, rows json.RawMessage
	if !fields(raw, map[string]any{"schema": &schema, "worktree_id": &p.Worktree, "observations": &rows},
		map[string]any{"current": &current, "workflow_roles": &roles}) ||
		schema != InputSchema || p.Worktree != id {
		return Publication{}, ErrInput
	}
	p.Cursor, p.Freshness = "offline", "unknown"
	if current != nil && !p.status(current) {
		return Publication{}, ErrInput
	}
	p.Roles = map[string]string{}
	if roles != nil && !walk(roles, func(key string, v json.RawMessage) bool {
		var role string
		if !identifier.MatchString(key) || p.Roles[key] != "" || len(p.Roles) >= maxEvents ||
			json.Unmarshal(v, &role) != nil || !slices.Contains([]string{"plan", "execute", "check", "advise"}, role) {
			return false
		}
		p.Roles[key] = role
		return true
	}) {
		return Publication{}, ErrInput
	}

	d := json.NewDecoder(bytes.NewReader(rows))
	if t, err := d.Token(); err != nil || t != json.Delim('[') {
		return Publication{}, ErrInput
	}
	type identity struct{ Source, ID string }
	seen := map[identity][32]byte{}
	for n := 0; d.More(); n++ {
		if n >= maxEvents {
			return Publication{}, ErrLimit
		}
		var row json.RawMessage
		var k identity
		if d.Decode(&row) != nil || json.Unmarshal(row, &k) != nil {
			return Publication{}, ErrInput
		}
		fingerprint, err := store.ValidateObservation(row, id, k.Source)
		if err != nil {
			return Publication{}, ErrInput
		}
		if old, ok := seen[k]; ok {
			if old != fingerprint {
				return Publication{}, ErrInput
			}
			continue
		}
		seen[k] = fingerprint
		p.Rows = append(p.Rows, store.Record{Body: row})
	}
	return p, nil
}

func (p *Publication) status(raw []byte) bool {
	var c quality.Current
	var stamp string
	var commit *string
	var primary, executable, implemented, verified, criteria uint64
	if !fields(raw, map[string]any{
		"worktree_id": &c.Worktree, "plan_id": &c.Plan, "plan_revision": &c.Revision, "graph_version": &c.Version,
		"context_id": &c.Context, "observed_at": &stamp, "freshness": &p.Freshness, "blocked": &c.Blocked,
		"primary": &primary, "executable": &executable, "implemented": &implemented, "verified": &verified,
		"with_criteria": &criteria, "event_ids": &p.Active,
	}, map[string]any{"git_head": &commit}) || c.Worktree != p.Worktree || !contextID.MatchString(c.Context) ||
		commit != nil && !gitHash.MatchString(*commit) || c.Version > 1<<53-1 || c.Revision > 1<<53-1 ||
		!slices.Contains([]string{"current", "stale", "unknown"}, p.Freshness) ||
		c.Blocked == nil || *c.Blocked > primary || executable > primary || len(p.Active) > maxEvents {
		return false
	}
	if commit != nil {
		c.Commit = *commit
	}
	c.At, _ = offline.Timestamp(stamp)
	c.Progress = &quality.Progress{
		Implemented: quality.Fraction{Part: implemented, Total: executable},
		Verified:    quality.Fraction{Part: verified, Total: primary},
	}
	c.Criteria = &quality.Fraction{Part: criteria, Total: executable}
	if _, err := quality.Analyze(c, nil); err != nil {
		return false
	}
	p.Current = &c
	return true
}
