# Delivery evidence dictionary

`Analyze` consumes one validated, authorized plan and explicit observation
clock. The report retains drill-down references inside the engine. A reference
identifies the worktree, plan, revision, graph version, context, occurrence
and observation clocks. A status or population reference has no event clock.
Only counts and their availability belong on the v1 client connection.

| Key | Definition and denominator |
| --- | --- |
| `implemented`, `implementation_bp` | Submitted executable nodes divided by all primary executable nodes, from native status. |
| `verified`, `verification_bp` | Primary nodes with recorded passed verification divided by all primary nodes. This count can survive a later edit. |
| `blocked` | Blocked nodes in the current native status. |
| `released` | Explicit release evidence for the current candidate. A completed plan alone cannot supply this value. |
| `current_proof`, `linked_revision` | Current candidate evidence supplied by an authority and matched to worktree, branch, commit, plan, revision, version and context. A match carries no approval decision. |
| `criteria_bp` | Primary executable nodes declaring at least one acceptance criterion divided by all such nodes. Criteria text stays local. |
| `coverage_bp` | Covered units divided by applicable units in an explicit candidate measurement. `CoverageGate` is a separate upstream decision. A missing capability is unconfirmed. |
| `submissions`, `reopened` | Published implementation and reopen events, including repeated occurrences under distinct IDs. |
| `pending`, `passed`, `failed` | Published audit occurrences across the plan's history. A pending review is a separate outcome. These counts do not describe current readiness. |
| `first_pass_bp` | Distinct subjects whose first definitive review passed divided by all subjects with a definitive review. Pending events and later decisions are omitted. |
| `rework_bp` | Distinct submitted subjects subsequently reopened divided by all distinct submitted subjects. Unlinked reopens are omitted. |
| `attempts.ROLE`, `success_bp.ROLE` | Explicit agent attempts and success among decisive outcomes for planner, executor, tester, advisor or auditor. Preserve independent verification separately from checking. |
| `unmapped_agents`, `automated_checks` | Explicit unknown-role attempts and deterministic checks remain separate. Lifecycle activity provides neither a reviewer identity nor a model invocation. |
| `wall_ms` | Union of closed task intervals between take/resume and pause/block/release/submission. A revision boundary or restoration breaks the interval. |
| `model_ms` | Sum of explicit agent durations only, including concurrent attempts. Missing samples reduce completeness. |

Rates retain the numerator, denominator, sample count and omitted count.
The integer `_bp` value uses basis points rounded down. An empty denominator
has a null value. Counts of observed events include zero only for an available
history. The engine rejects mixed registrations, conflicting IDs, conflicting
versions and future observations before calculating results.

The 5.3 reader exposes native progress, criteria presence, blocked work,
observed Git revision and lifecycle events. A commit at read time cannot
link historical audits to the current source. Release, model durations,
independent role verdicts and coverage require additional explicit evidence.
