package plan

// Measurements are observations, never a gate decision. The latest attempt
// of a named run can report either tests or coverage, or both.
type Measurements struct {
	Runs    []Run   `json:"runs,omitempty"`
	History []Round `json:"history,omitempty"`
	Partial bool    `json:"partial,omitempty"`
	Issue   string  `json:"issue,omitempty"`
}

type Run struct {
	ID       string    `json:"id"`
	Attempt  uint64    `json:"attempt"`
	At       string    `json:"at"`
	Task     string    `json:"task,omitempty"`
	Tests    *Tests    `json:"tests,omitempty"`
	Coverage *Coverage `json:"coverage,omitempty"`
}

type Tests struct {
	Format string `json:"format"`
	Counts
}

type Counts struct {
	Passed  uint64 `json:"passed"`
	Failed  uint64 `json:"failed"`
	Skipped uint64 `json:"skipped"`
}

type Round struct {
	Task  string `json:"task"`
	Round uint64 `json:"round"`
	Counts
}

type Coverage struct {
	Files     uint64   `json:"files"`
	Scope     string   `json:"scope"`
	Base      string   `json:"base,omitempty"`
	Covered   uint64   `json:"covered"`
	Total     uint64   `json:"total"`
	Uncovered []string `json:"uncovered,omitempty"`
}
