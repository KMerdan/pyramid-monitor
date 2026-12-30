# Worktree token accounting

Call `usage.Analyze(scope, evidence)` with an authorized worktree ID, a trusted
active plan ID, a fixed clock and the complete evidence available through that
clock. A blank plan selects host data only. Dates are resolved by the caller.
Supply either two zero bounds or an inclusive start and exclusive end.
Reconciliation includes earlier launch links and request deltas outside the
window. Only occurrences in the window contribute to its totals.

## Use recorded evidence

The [service projection](../../internal/usage/) accepts validated history from
one store publication. Include opt-in evidence from the same scoped Pyramid
read. Keep those private join keys out of serialized snapshots.

```go
report, err := usage.Analyze(reg.ID(), planID, history, start, end, asOf, view.Usage...)
if err != nil {
    return err
}
metrics := usage.Metrics(report)
```

Select the active plan from the validated publication. Route `report.ByRole["check"]`
to the Core Check persona, including reviews, Check work and formal audits.
The other Core keys are `plan`, `execute` and `advise`. An explicit worker role
such as `tester` is preserved independently. Unrecognized roles are
`unclassified`. The v1 projection uses fixed names for the four Core
personas, including `measured_tokens.role.check` and
`estimated_tokens.role.check`. Full local breakdowns include only anonymous
session labels scoped to the worktree.

| Evidence | Treatment |
| --- | --- |
| Codex request | Count one delta per unique source and occurrence ID. The turn digest is the host identity. The origin digest labels a session. |
| Cumulative turn | Check request inputs, outputs and available subsets. A mismatch keeps the measured request subtotal unassigned. A solitary cumulative row supplies no request or token count. |
| Launch or receipt | Match a unique workflow attempt or host turn. Multiple owners, foreign plans and inconsistent identities block attribution. Count receipts separately from calls. |
| Pyramid estimate | Keep the independent text estimate even when measured data arrives. A recorded input with null output contributes a partial estimate. |
| Document | Retain a supplied token count separately. No prompt cost or request count can be inferred from a retained artifact. |

The [optional Pyramid reader](../../adapter/pyramid/usage.go) checks the selected
plan and the model policy named by the row, either the active one or one that
a published reselection of the same plan replaced. It accepts only top-level model-run receipts with a
matching canonical binding and output digest, plus count-only files from
`model-runs/estimates/`. It skips helpers and notes. A receipt filename binds
the output digest and routing data. It does not authenticate the host
observation. The reader also checks the selected and effective models and
requires a matching turn digest from the authorized host ledger. Untimed
receipts observed by the cutoff can supply a link. Only all-history snapshots
count these receipts. Neither file modification nor observation time supplies
an occurrence date.

The v1 Codex projection omits retry ordinals, cached input and reasoning
output. Keep those amounts unavailable. When a private Codex scan is
available, `internal/usage.Private` preserves both subsets. Use one
representation for each occurrence. Only an explicit ordinal above one
establishes a retry. The v1 Pyramid lifecycle events alone supply no usage.
The projection also accepts explicitly published `pyramid.launch` and
`pyramid.receipt` events and estimated `pyramid.estimate` and
`pyramid.document` counters from `pyramid.core` or `pyramid.usage`. Only a
launch can use its v1 evidence reference as a turn join key.

The [local history adapter](../../adapter/history/) also supplies ordinary
Codex, Claude Code and OpenCode requests. It reconciles copies and hook
overlap before analysis. The engine rejects conflicting model keys for
attribution and exposes a finite set of model families to the live service.

## Interpret the report

A nil amount means unavailable. An explicit zero remains zero. Measured
coverage is partial when known requests coexist with incomplete counters,
disputes or workflow activity without matching deltas. Missing component
counts identify partial estimates, unknown retry ordinals and absent subsets.
Freshness is conservative across contributing evidence. For a replay, the
latest observation determines freshness. A conflict discards the disputed
occurrence. Store rejection counters belong to the publication and must be
reported separately because rejected bodies never enter store history.

Every breakdown is a view of the same totals. A shared turn counts once
overall and once in each contributing session. Unassigned request tokens
remain in the worktree total under an explicit reason. Never add these
breakdowns together.

## Reproduce the hand ledger

Run `go test -count=1 -race -v ./engine/usage ./internal/usage ./adapter/pyramid`.
The fixtures use synthetic observations, a temporary SQLite grant and
independently computed Python receipt digests.

| Fixture | Expected output |
| --- | --- |
| Request replay | 100 repeated once plus a 40 retry gives 140 measured, 2 requests, 1 turn, 1 retry. The estimate remains 120. Cached 60 and reasoning 6 are subsets. |
| Week crossing the New York DST change | 100 plan, 15 test, 10 advise and 25 unassigned give 150 measured. Session subtotals are 115 and 35. Execution has 120 estimated and 23 document tokens. There are 7 requests, 6 turns, 3 receipts and 5 tasks. |
| Exclusions and missing data | Foreign worktree and foreign plan each exclude one row. The shared turn accounts for 14 unassigned tokens and a foreign link for 11. One request lacks input. |
| Core receipt | The exact worker digest links 100 to audit and Check. Execution retains 120 plus a partial 80 estimate. One receipt is visible in the snapshot and none are dated. |
