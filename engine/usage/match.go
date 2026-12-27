package usage

// An absent field can be supplied by an exact link. Two distinct non-empty
// values never resolve by input order, priority, phase or time.
func merge(dst *Identity, src Identity) bool {
	fill := func(a *string, b string) bool {
		if *a == "" {
			*a = b
		}
		return b == "" || *a == b
	}
	return fill(&dst.ModelKey, src.ModelKey) && fill(&dst.PlanID, src.PlanID) && fill(&dst.Attempt, src.Attempt) &&
		fill(&dst.TurnID, src.TurnID) && fill(&dst.Session, src.Session) &&
		fill(&dst.Task, src.Task) && fill(&dst.Phase, src.Phase) && fill(&dst.Role, src.Role)
}

type link struct {
	Identity
	ambiguous, receipt bool
}

type links map[string]link

func (m links) bind(key string, id Identity) {
	if key == "" {
		return
	}
	l := m[key]
	l.ambiguous = l.ambiguous || !merge(&l.Identity, id)
	m[key] = l
}

type index struct {
	attempt, turn                 links
	foreignTurns, foreignAttempts map[string]bool
	counters                      map[string]*counters
}

func (x *index) dispute(e Evidence) {
	switch e.Kind {
	case Turn, Request:
		if e.TurnID != "" {
			x.turnCounters(e.TurnID).conflict = true
		}
	case Receipt, Launch:
		if e.TurnID != "" {
			x.turn[e.TurnID] = link{ambiguous: true}
		}
		if e.Attempt != "" {
			x.attempt[e.Attempt] = link{ambiguous: true}
		}
	}
}

func (x *index) turnCounters(id string) *counters {
	if x.counters[id] == nil {
		x.counters[id] = new(counters)
	}
	return x.counters[id]
}

func (x *index) observe(e Evidence) {
	switch e.Kind {
	case Launch, Receipt:
		x.attempt.bind(e.Attempt, e.Identity)
		x.turn.bind(e.TurnID, e.Identity)
		if e.Kind == Receipt && e.TurnID != "" {
			l := x.turn[e.TurnID]
			l.ambiguous = l.ambiguous || e.SharedTurn || l.receipt
			l.receipt = true
			x.turn[e.TurnID] = l
		}
	case Request, Turn:
		x.turnCounters(e.TurnID).observe(e)
	}
}

func (x *index) match(e Evidence) (Evidence, string) {
	unassigned := func(reason string) (Evidence, string) {
		e.Identity = Identity{Session: e.Session, TurnID: e.TurnID}
		return e, reason
	}
	id := e.Identity
	if e.Kind == Request {
		if reason := x.counters[e.TurnID].problem(); reason != "" {
			return unassigned(reason)
		}
		if e.PlanID == "" && x.foreignAttempts[e.Attempt] {
			if _, local := x.attempt[e.Attempt]; local {
				return unassigned("ambiguous_attempt")
			}
			return unassigned("foreign_plan")
		}
		if x.foreignTurns[e.TurnID] {
			return unassigned("foreign_plan")
		}
		// A host turn may have multiple owners. The session remains
		// usable as an independent dimension, never as a workflow key.
		l := x.turn[e.TurnID]
		if l.ambiguous || x.counters[e.TurnID].shared {
			return unassigned("shared_turn")
		}
		if !merge(&id, l.Identity) {
			return unassigned("identity_conflict")
		}
	}
	if id.Attempt != "" {
		l := x.attempt[id.Attempt]
		if l.ambiguous {
			return unassigned("ambiguous_attempt")
		}
		if !merge(&id, l.Identity) {
			return unassigned("identity_conflict")
		}
	}
	e.Identity = id
	if e.Phase == "" {
		if e.Attempt == "" {
			return e, "no_identity"
		}
		return e, "no_phase"
	}
	return e, ""
}

// Turn totals can check deltas, never replace them. The four overlapping
// counters are compared independently, including subsets when both known.
type counters struct {
	sums                                   [4]int64
	missing                                [4]bool
	totals                                 [4]Count
	session                                string
	shared, conflict, hasTurn, hasRequests bool
}

func (c *counters) observe(e Evidence) {
	c.conflict = c.conflict || e.Disputed
	c.shared = c.shared || e.SharedTurn
	if e.Kind == Turn {
		c.hasTurn = true
	} else {
		c.hasRequests = true
		if e.Session != "" {
			if c.session != "" && c.session != e.Session {
				c.shared = true
			}
			c.session = e.Session
		}
	}
	for i, n := range [...]Count{e.Input, e.Output, e.CachedInput, e.ReasoningOutput} {
		if e.Kind == Turn {
			if n.Known {
				if c.totals[i].Known && c.totals[i] != n {
					c.conflict = true
				}
				c.totals[i] = n
			}
			continue
		}
		c.missing[i] = c.missing[i] || !n.Known
		if n.Value > maxCount-c.sums[i] {
			c.conflict = true
		} else {
			c.sums[i] += n.Value
		}
	}
}

func (c *counters) problem() string {
	if c.conflict {
		return "turn_conflict"
	}
	if !c.hasTurn {
		return ""
	}
	if !c.hasRequests {
		return "missing_requests"
	}
	for i, n := range c.totals {
		if n.Known && (c.sums[i] > n.Value || !c.missing[i] && c.sums[i] != n.Value) {
			return "turn_conflict"
		}
	}
	if !c.totals[0].Known || !c.totals[1].Known || c.missing[0] || c.missing[1] {
		return "incomplete_turn"
	}
	return ""
}
