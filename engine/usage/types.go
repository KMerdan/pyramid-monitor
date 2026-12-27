// Package usage reconciles observations for one authorized worktree. It has
// no clock, storage, host discovery or access to conversation content.
package usage

import "time"

// Scope uses occurrence times. Start is inclusive, End exclusive and AsOf
// inclusive. Zero Start and End select all history through AsOf. An empty
// PlanID permits host observations only.
type Scope struct {
	WorktreeID, PlanID string
	Start, End, AsOf   time.Time
}

// Kind identifies the evidence, independently of the workflow phase.
type Kind string

const (
	Request  Kind = "request"
	Turn     Kind = "turn"
	Launch   Kind = "launch"
	Receipt  Kind = "receipt"
	Estimate Kind = "estimate"
	Document Kind = "document"
)

// Count distinguishes a measured zero from missing data.
type Count struct {
	Value int64
	Known bool
}

func Known(n int64) Count { return Count{n, true} }

// Identity contains only explicit, private join keys. Attempt is a workflow
// launch, distinct from both a host turn and a host request retry.
type Identity struct {
	// ModelKey checks exact host/receipt agreement when both provide a model.
	ModelKey                               string `json:"-"`
	PlanID, Attempt, TurnID, Session, Task string
	Phase, Role                            string
}

// Evidence uses Source and ID for occurrence identity. For a request the ID
// must identify one host response or one specific request attempt. Number is
// its one-based retry ordinal when supplied by the host, zero when unknown.
// Use Input and Output for host deltas and cumulative turn counters. Use
// Tokens only for estimates or retained documents. A receipt without an
// occurrence time needs ObservedAt and only counts in an all-history snapshot.
type Evidence struct {
	WorktreeID, Source, ID string
	Kind                   Kind
	At, ObservedAt         time.Time
	Freshness              string
	Identity
	Number int
	// PartialEstimate preserves a known input subtotal when output was not recorded.
	PartialEstimate bool
	// SharedTurn marks a host turn with more than one possible owner.
	SharedTurn bool
	// Disputed keeps a measured subtotal out of workflow attribution.
	Disputed                                            bool
	Model                                               string
	Input, Output, CachedInput, ReasoningOutput, Tokens Count
}

// Summary contains independent series. A nil amount is unavailable. Numeric
// counts enumerate evidence present in the selection. Coverage applies to
// measured tokens. Missing counts describe incomplete observations by kind.
type Summary struct {
	Measured        *int64           `json:"measured_tokens"`
	Estimated       *int64           `json:"estimated_tokens"`
	DocumentTokens  *int64           `json:"document_tokens"`
	Input           *int64           `json:"input_tokens"`
	Output          *int64           `json:"output_tokens"`
	CachedInput     *int64           `json:"cached_input_tokens"`
	ReasoningOutput *int64           `json:"reasoning_output_tokens"`
	Retries         *int64           `json:"retries"`
	Requests        int64            `json:"requests"`
	Turns           int64            `json:"turns"`
	Attempts        int64            `json:"attempts"`
	Tasks           int64            `json:"tasks"`
	Receipts        int64            `json:"receipts"`
	Missing         map[string]int64 `json:"missing,omitempty"`
	Coverage        string           `json:"coverage"`
	Freshness       string           `json:"freshness"`
}

// Report never contains a binding, plan, attempt, task, or host identifier.
// Unassigned and the other breakdowns are alternative views of Total, never
// additional token charges. Excluded records make no contribution to Total.
type Report struct {
	Total      Summary            `json:"total"`
	ByPhase    map[string]Summary `json:"by_phase"`
	ByRole     map[string]Summary `json:"by_role"`
	BySession  map[string]Summary `json:"by_session"`
	ByModel    map[string]Summary `json:"-"`
	BySource   map[string]Summary `json:"by_source"`
	Unassigned map[string]Summary `json:"unassigned"`
	Excluded   map[string]int64   `json:"excluded"`
	Duplicates int64              `json:"duplicates"`
}
