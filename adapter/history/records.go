// Package history projects explicitly selected local agent records into
// count-only host evidence. It never discovers accounts or opens a network.
package history

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"time"

	"github.com/KMerdan/pyramid-monitor/engine/usage"
)

// Match the canonical JSON array used by the Codex hook and Core receipts.
func digest(values ...any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(values)
	h := sha256.Sum256(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	return hex.EncodeToString(h[:])
}

type counters struct {
	Input     *int64 `json:"input_tokens"`
	Output    *int64 `json:"output_tokens"`
	Cached    *int64 `json:"cached_input_tokens"`
	Reasoning *int64 `json:"reasoning_output_tokens"`
	Total     *int64 `json:"total_tokens"`
	Read      *int64 `json:"cache_read_input_tokens"`
	Write     *int64 `json:"cache_creation_input_tokens"`
}

func optional(n *int64) usage.Count {
	if n == nil {
		return usage.Count{}
	}
	return usage.Known(*n)
}

func (c counters) apply(r *usage.Evidence) bool {
	if c.Input == nil || c.Output == nil {
		return false
	}
	for _, n := range []*int64{c.Input, c.Output, c.Read, c.Write, c.Cached, c.Reasoning} {
		if n != nil && (*n < 0 || *n > 1e10) {
			return false
		}
	}
	i, o := *c.Input, *c.Output
	if r.Source == "codex" {
		if c.Total != nil && *c.Total != i+o {
			return false
		}
		r.CachedInput = optional(c.Cached)
	} else {
		// Claude and OpenCode separate fresh, cached and cache-write input.
		i += optional(c.Read).Value + optional(c.Write).Value
		r.CachedInput = optional(c.Read)
		if r.Source == "opencode" {
			o += optional(c.Reasoning).Value
		}
	}
	r.Input, r.Output, r.ReasoningOutput = usage.Known(i), usage.Known(o), optional(c.Reasoning)
	return r.CachedInput.Value <= i && r.ReasoningOutput.Value <= o
}

type batch struct {
	rows     []usage.Evidence
	partial  bool
	affected map[string]bool
}

// A partial write in one known worktree does not invalidate its neighbors.
// A source-wide read error has no reliable project identity.
func (b *batch) problem(project string) {
	if project == "" {
		b.partial = true
		return
	}
	if b.affected == nil {
		b.affected = map[string]bool{}
	}
	b.affected[project] = true
}

func (b *batch) add(source, worktree, session, turn, id, model string, at time.Time, c counters) {
	if worktree == "" {
		return
	}
	r := usage.Evidence{Kind: usage.Request, At: at.UTC(), Freshness: "current", Source: source,
		WorktreeID: worktree, ID: id, Model: usage.ModelGroup(model),
		Identity: usage.Identity{ModelKey: usage.ModelKey(model), Session: digest(source, session), TurnID: turn}}
	if session == "" || id == "" || turn == "" || at.IsZero() || !c.apply(&r) || len(b.rows) >= rowLimit {
		b.problem(worktree)
		return
	}
	b.rows = append(b.rows, r)
}

// Decode just the metadata and the numerical fields. Content, tools,
// environment, and user messages never enter the index.
type codexLine struct {
	Type, Timestamp, ID string
	Payload             struct {
		ID, Type, Model string
		Cwd             *string
		Turn            string `json:"turn_id"`
		Info            *struct {
			Last  *counters `json:"last_token_usage"`
			Total *counters `json:"total_token_usage"`
		}
	}
}

type conversation struct {
	session, root, project, turn, model, previous, eventID string
	ordinal                                                int
}

func (s *conversation) codex(line []byte, projects map[string]string, b *batch) {
	if !bytes.Contains(line, []byte("token_count")) && !bytes.Contains(line, []byte("session_meta")) && !bytes.Contains(line, []byte("turn_context")) {
		return
	}
	var e codexLine
	if json.Unmarshal(line, &e) != nil {
		b.problem(s.project)
		*s = conversation{}
		return
	}
	p := e.Payload
	switch e.Type {
	case "session_meta":
		if s.session != p.ID {
			*s = conversation{session: p.ID}
		}
		if p.Cwd != nil {
			s.root = projects[*p.Cwd]
		} else {
			s.root = ""
		}
		s.project = s.root
	case "turn_context":
		s.turn, s.model, s.project = p.Turn, p.Model, s.root
		if p.Cwd != nil {
			s.project = projects[*p.Cwd]
		}
	case "event_msg":
		if p.Type != "token_count" || p.Info == nil {
			return
		}
		ev := e.ID
		if ev == "" {
			ev = p.ID
		}
		// A replayed cumulative counter is not another request. Never
		// add a cumulative total, including after a model switch.
		total := ""
		if p.Info.Total != nil {
			total = digest(p.Info.Total)
			if s.previous == total && (ev == "" || ev == s.eventID) {
				return
			}
			s.previous, s.eventID = total, ev
		}
		if s.project == "" {
			return
		}
		if p.Info.Last == nil {
			b.problem(s.project)
			return
		}
		at, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
		turn := digest(s.session, s.turn)
		scope := s.turn
		if scope == "" {
			// No join to a receipt or another session without a turn ID.
			scope = digest("legacy", s.session)
			turn = digest(scope, e.Timestamp, total, ev)
		}
		// Separate turns of parallel workers even if their root turn is shared.
		// The occurrence key survives a copied transcript with a new session ID.
		id := digest("codex", scope, e.Timestamp, total)
		if ev != "" {
			id = digest("codex", scope, e.Timestamp, total, ev)
		} else if total == "" {
			s.ordinal++
			id = digest("codex", scope, e.Timestamp, s.ordinal)
		}
		b.add("codex", s.project, s.session, turn, id, s.model, at, *p.Info.Last)
	}
}

func claude(line []byte, projects map[string]string, b *batch) {
	if !bytes.Contains(line, []byte(`"usage"`)) {
		return
	}
	var e struct {
		Type, Cwd, Timestamp, SessionID string
		Message                         struct {
			ID, Model string
			Usage     *counters
		}
	}
	if json.Unmarshal(line, &e) != nil {
		b.partial = true
		return
	}
	m := e.Message
	if e.Type != "assistant" || m.Usage == nil || m.Model == "<synthetic>" {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
	if projects[e.Cwd] == "" {
		return
	}
	if m.ID == "" {
		b.problem(projects[e.Cwd])
		return
	}
	b.add("claude", projects[e.Cwd], e.SessionID, digest("claude", e.SessionID, m.ID), digest("claude", m.ID), m.Model, at, *m.Usage)
}

func parse(ctx context.Context, input io.Reader, source string, projects map[string]string) (batch, error) {
	var b batch
	var s conversation
	r := bufio.NewReaderSize(input, 64<<10)
	var line []byte
	skip := false
	for {
		if err := ctx.Err(); err != nil {
			return batch{}, err
		}
		part, err := r.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull && err != io.EOF {
			return batch{}, err
		}
		if !skip && len(line)+len(part) > 4<<20 {
			skip = true
			b.problem(s.project)
			s = conversation{}
		}
		if !skip {
			line = append(line, part...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if !skip && len(bytes.TrimSpace(line)) != 0 {
			if err == io.EOF && !json.Valid(line) {
				b.problem(s.project)
				break
			}
			if source == "codex" {
				s.codex(line, projects, &b)
			} else {
				claude(line, projects, &b)
			}
		}
		if err == io.EOF {
			break
		}
		skip = false
		line = line[:0]
	}
	return b, nil
}
