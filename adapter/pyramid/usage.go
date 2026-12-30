package pyramid

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/KMerdan/pyramid-monitor/engine/usage"
)

// Match Core's sorted compact UTF-8 JSON and the Codex observer's turn key.
// Inputs are JSON values, never whole files or pretty-printed JSON.
func usageHash(value any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(value) != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(bytes.TrimSuffix(b.Bytes(), []byte("\n"))))
}

func hexadecimal(s string, size int) bool {
	return len(s) == size && strings.Trim(s, "0123456789abcdef") == ""
}

// contentHash is the short digest in the name of a receipt that was kept.
// Numbers stay as written, so that a fraction keeps its digest.
func contentHash(data []byte) string {
	var record map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if d.Decode(&record) != nil {
		return ""
	}
	return usageHash(record)[:16]
}

type route struct {
	Plan            string `json:"plan_id"`
	Policy          string `json:"policy_sha256"`
	Role, Operation string
	Node            json.RawMessage
}

// Keep the actual Core persona separate from the operation. A Check worker
// may review, perform a task, or produce the formal audit.
func (r route) identity() (usage.Identity, bool) {
	id := usage.Identity{PlanID: r.Plan, Role: r.Role}
	if string(r.Node) != "null" {
		var node string
		if json.Unmarshal(r.Node, &node) != nil || !key.MatchString(node) {
			return id, false
		}
		id.Task = usageHash(node)
	}
	switch r.Operation {
	case "plan", "replan", "expand":
		id.Phase = "plan"
		return id, r.Role == "plan"
	case "review", "audit":
		id.Phase = "test"
		if r.Operation == "audit" {
			id.Phase = "audit"
		}
		return id, r.Role == "check"
	case "advise":
		id.Phase = "advise"
		return id, r.Role == "advise"
	case "work":
		if id.Task == "" {
			return id, false
		}
		switch r.Role {
		case "plan", "execute", "advise":
			id.Phase = r.Role
		case "check":
			id.Phase = "test"
		}
	}
	return id, id.Phase != ""
}

type routingPolicy struct {
	plan, hash      string
	host            string
	roles, resolved map[string]string
}

// selections holds the plan's active policy and those it replaced, by digest.
// A run is only ever checked against the one policy it names.
type selections map[string]routingPolicy

func (known selections) estimate(data []byte) (usage.Evidence, bool) {
	var row struct {
		route
		Schema string
		At     time.Time
		Input  *int64
		Output json.RawMessage
	}
	var e usage.Evidence
	if decode(data, &row) != nil || row.Schema != "pyramid-estimate-v1" || row.At.IsZero() || row.Input == nil || *row.Input < 0 || *row.Input > 1e9 {
		return e, false
	}
	policy, selected := known[row.Policy]
	id, ok := row.identity()
	if !ok || !selected || row.Plan != policy.plan || policy.roles[id.Role] == "" {
		return e, false
	}
	e.Identity, e.Kind, e.At = id, usage.Estimate, row.At.UTC()
	e.Tokens = usage.Known(*row.Input)
	if string(row.Output) == "null" {
		e.PartialEstimate = true
	} else {
		var output int64
		if json.Unmarshal(row.Output, &output) != nil || output < 0 || output > 1e9 {
			return e, false
		}
		e.Tokens.Value += output
	}
	return e, true
}

// Only the binding and output digest determine the filename. Check the host
// observation separately. A valid foreign binding may veto a shared turn,
// but its data must never be returned to the caller.
func (known selections) receipt(data []byte, name string) (usage.Evidence, string, bool) {
	var row struct {
		Schema      string
		Binding     json.RawMessage
		Output      string `json:"output_sha256"`
		Observation struct{ Session, Turn, Requested, Effective string }
	}
	var e usage.Evidence
	if decode(data, &row) != nil || row.Schema != "pyramid-model-run-v1" || !checkpointID.MatchString(row.Output) {
		return e, "", false
	}
	var binding map[string]any
	d := json.NewDecoder(bytes.NewReader(row.Binding))
	d.UseNumber()
	if d.Decode(&binding) != nil || usageHash([]any{binding, row.Output}) != name {
		return e, "", false
	}
	var b struct {
		route
		Host, Model, Resolved string
	}
	if json.Unmarshal(row.Binding, &b) != nil {
		return e, "", false
	}
	o := row.Observation
	if o.Session == "" || o.Turn == "" || len(o.Session) > 256 || len(o.Turn) > 256 {
		return e, "", false
	}
	turn := ""
	if b.Host == "codex" {
		turn = usageHash([]string{o.Session, o.Turn})
	}
	policy, selected := known[b.Policy]
	id, ok := b.identity()
	if !ok || !selected || b.Plan != policy.plan || b.Host != policy.host ||
		b.Model == "" || b.Model != policy.roles[b.Role] || o.Requested != b.Model || o.Effective == "" {
		return e, turn, false
	}
	switch b.Host {
	case "codex":
		if o.Effective != b.Model {
			return e, turn, false
		}
	case "claude":
		if b.Resolved != policy.resolved[b.Role] || o.Effective != strings.TrimSuffix(b.Resolved, "[1m]") {
			return e, turn, false
		}
	default:
		return e, "", false
	}
	id.ModelKey = usage.ModelKey(o.Effective)
	e.Kind, e.Identity, e.TurnID = usage.Receipt, id, turn
	return e, turn, true
}

// usage is called only inside an opted-in Reader.Read, between publication
// checks. Inspect the active selection, top-level content-addressed receipts
// and count-only estimates. Never descend into helpers or notes. Selections
// replaced earlier in this plan come from its validated event chain.
func (r *Reader) usage(ctx context.Context, p publication, observed time.Time, earlier ...routingPolicy) ([]usage.Evidence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	meta := filepath.Join(r.config.Root, ".pyramid")
	runs := filepath.Join(meta, "model-runs")
	if _, err := os.Lstat(runs); os.IsNotExist(err) {
		return nil, nil
	}
	if err := located(runs); err != nil {
		return nil, err
	}
	var plan struct {
		Plan     string `json:"plan_id"`
		Revision int
		Policy   json.RawMessage `json:"model_policy"`
	}
	if err := readJSON(filepath.Join(meta, "plan.json"), maxFile, &plan); err != nil {
		return nil, err
	}
	if plan.Plan != p.plan || plan.Revision != p.context.PlanRevision {
		return nil, ErrChanged
	}
	if len(plan.Policy) == 0 {
		return nil, nil
	}
	var selected struct {
		Host            string
		Roles, Resolved map[string]string
	}
	var policy map[string]any
	if decode(plan.Policy, &selected) != nil || json.Unmarshal(plan.Policy, &policy) != nil {
		return nil, ErrInvalid
	}
	picks := selections{}
	for _, old := range earlier {
		picks[old.hash] = old
	}
	active := routingPolicy{plan.Plan, usageHash(policy), selected.Host, selected.Roles, selected.Resolved}
	picks[active.hash] = active

	var rows []usage.Evidence
	owners, runsSeen := map[string]int{}, map[string]bool{}
	remaining := int64(maxBytes)
	for _, spec := range []struct {
		dir   string
		size  int
		limit int64
	}{{runs, 64, 1 << 20}, {filepath.Join(runs, "estimates"), 32, 4096}} {
		if _, err := os.Lstat(spec.dir); os.IsNotExist(err) {
			continue
		}
		dir, _, err := open(spec.dir, true)
		if err != nil {
			return nil, err
		}
		names, err := dir.Readdirnames(maxEntries + 1)
		dir.Close()
		if err != nil && err != io.EOF {
			return nil, ErrScope
		}
		if len(names) > maxEntries {
			return nil, ErrLimit
		}
		slices.Sort(names)
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// A later Check with an equal result takes over the file name. Core
			// then keeps the earlier receipt beside it, as NAME.DIGEST.json.
			stem, ok := strings.CutSuffix(name, ".json")
			base, digest, kept := strings.Cut(stem, ".")
			if !ok || !hexadecimal(base, spec.size) || kept && (spec.dir != runs || !hexadecimal(digest, 16)) {
				continue
			}
			data, _, err := readFile(filepath.Join(spec.dir, name), min(remaining, spec.limit))
			if err != nil {
				return nil, err
			}
			remaining -= int64(len(data))
			var e usage.Evidence
			if spec.dir == runs {
				// One run can be there twice, under both names.
				run := base + "." + contentHash(data)
				if kept && stem != run || runsSeen[run] {
					continue
				}
				runsSeen[run] = true
				var turn string
				e, turn, ok = picks.receipt(data, base)
				if turn != "" {
					owners[turn]++
				}
			} else {
				e, ok = picks.estimate(data)
			}
			if !ok {
				continue
			}
			e.WorktreeID, e.Source, e.ID = r.config.WorktreeID, "pyramid.usage", stem
			e.ObservedAt, e.Freshness = observed, "current"
			rows = append(rows, e)
		}
	}
	for i, e := range rows {
		rows[i].SharedTurn = owners[e.TurnID] > 1
	}
	return rows, ctx.Err()
}
