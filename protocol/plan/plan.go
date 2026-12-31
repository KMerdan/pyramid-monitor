// Package plan contains display-only fields requested by an authorized local
// client. Nothing here belongs to observations, reports or persisted history.
package plan

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"time"
)

// Publish conventional numbered plan and task references only. Never
// forward arbitrary labels, prompts, actor names, checkpoints or Git paths.
var numbered = regexp.MustCompile("^(PLAN|OUTCOME|TASK|RESEARCH|GATE)-[0-9]{1,10}$")

func Reference(scope, id string) string {
	if id == "" || numbered.MatchString(id) {
		return id
	}
	return fmt.Sprintf("REF-%X", sha256.Sum256([]byte(scope+"\x00"+id)))[:14]
}

type Details struct {
	Measurements *Measurements `json:"measurements,omitempty"`
	Title        string        `json:"title"`
	Nodes        []Node        `json:"nodes"`
	Groups       [][]string    `json:"groups,omitempty"`
	Serial       []string      `json:"serial,omitempty"`
	Conflicts    []Conflict    `json:"conflicts,omitempty"`
	Gate         string        `json:"gate,omitempty"`
	Outcome      string        `json:"outcome,omitempty"`
	Events       []Event       `json:"events,omitempty"`
	Omitted      int           `json:"omitted,omitempty"`
	MoreProofs   *uint64       `json:"moreProofs,omitempty"`
	Coverage     string        `json:"coverage,omitempty"`
}

type Node struct {
	Counts       []int    `json:"counts,omitempty"`
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Kind         string   `json:"kind"`
	Execution    string   `json:"execution"`
	Verification string   `json:"verification"`
	Health       string   `json:"health,omitempty"`
	Proof        string   `json:"proof,omitempty"`
	Blocked      bool     `json:"blocked,omitempty"`
	Requires     []string `json:"requires,omitempty"`
	Requirements []string `json:"requirements,omitempty"`
	Criteria     []string `json:"criteria,omitempty"`
	Evidence     []string `json:"evidence,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	Pause        *Pause   `json:"pause,omitempty"`
}
type Pause struct {
	Mode     string `json:"mode"`
	Deadline string `json:"deadline,omitempty"`
}
type Conflict struct {
	Tasks   []string `json:"tasks"`
	Reasons []string `json:"reasons"`
}
type Event struct {
	Type string    `json:"type"`
	At   time.Time `json:"at"`
	Node string    `json:"node,omitempty"`
}

// Inspection is bound to a single publication and a selection, never an
// arbitrary command or file name. Proof positions follow plan order.
type Inspection struct {
	Proofs     []Proof    `json:"proofs,omitempty"`
	Step       string     `json:"step,omitempty"`
	Conflicts  []Conflict `json:"conflicts,omitempty"`
	Links      []Link     `json:"links,omitempty"`
	Definition *Node      `json:"definition,omitempty"`
}
type Link struct {
	ID     string   `json:"id"`
	Values []string `json:"values"`
}
type Proof struct {
	Index   int    `json:"index"`
	Action  string `json:"action"`
	Audited int    `json:"audited"`
}

// Compact preserves the full directory, denominators and dependency graph.
// A click retrieves just the selected definition on a large publication.
func (d Details) Compact() *Details {
	d.Nodes = append([]Node(nil), d.Nodes...)
	for i := range d.Nodes {
		n := &d.Nodes[i]
		n.Counts = []int{len(n.Criteria), len(n.Evidence)}
		n.Criteria, n.Evidence, n.Scopes = nil, nil, nil
	}
	return &d
}
