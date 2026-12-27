// Package insights defines the bounded optional v1.1 snapshot projection.
// Only local display references, categorical facts and counters belong here.
package insights

type Details struct {
	Lifecycle      string   `json:"lifecycle,omitempty"`
	Action         string   `json:"action,omitempty"`
	Blocker        string   `json:"blocker,omitempty"`
	Review         string   `json:"review,omitempty"`
	SourceCheck    string   `json:"sourceCheck,omitempty"`
	SavedNext      string   `json:"savedNext,omitempty"`
	Owner          string   `json:"owner,omitempty"`
	Gate           string   `json:"gate,omitempty"`
	Scope          string   `json:"scope,omitempty"`
	Joint          string   `json:"joint,omitempty"`
	Verification   string   `json:"verification,omitempty"`
	Returned       string   `json:"returned,omitempty"`
	Audit          string   `json:"audit,omitempty"`
	Plan           string   `json:"plan,omitempty"`
	Outcome        string   `json:"outcome,omitempty"`
	Task           string   `json:"task,omitempty"`
	Related        string   `json:"related,omitempty"`
	SavedTask      string   `json:"savedTask,omitempty"`
	Affected       string   `json:"affected,omitempty"`
	Proof          string   `json:"proof,omitempty"`
	Commit         string   `json:"commit,omitempty"`
	Branch         string   `json:"branch,omitempty"`
	Deadline       string   `json:"deadline,omitempty"`
	Revision       uint64   `json:"revision,omitempty"`
	Version        uint64   `json:"version,omitempty"`
	Checkpoint     uint64   `json:"checkpoint,omitempty"`
	Handoff        uint64   `json:"handoff,omitempty"`
	HiddenSessions uint64   `json:"hiddenSessions,omitempty"`
	Events         []Event  `json:"events,omitempty"`
	Series         []Series `json:"series,omitempty"`
}

type Event struct {
	Kind string `json:"kind"`
	At   string `json:"at"`
	Task string `json:"task,omitempty"`
}

// A nil amount is missing. Labels are fixed roles, phases or one-based
// positions in a scoped list, never local identifiers.
type Series struct {
	Dimension       string  `json:"dimension"`
	Label           string  `json:"label"`
	Measured        *uint64 `json:"measured,omitempty"`
	Estimated       *uint64 `json:"estimated,omitempty"`
	Document        *uint64 `json:"document,omitempty"`
	Requests        *uint64 `json:"requests,omitempty"`
	Retries         *uint64 `json:"retries,omitempty"`
	Attempts        *uint64 `json:"attempts,omitempty"`
	Successes       *uint64 `json:"successes,omitempty"`
	Samples         *uint64 `json:"samples,omitempty"`
	Omitted         *uint64 `json:"omitted,omitempty"`
	Partial         bool    `json:"partial,omitempty"`
	EstimatePartial bool    `json:"estimatePartial,omitempty"`
}
