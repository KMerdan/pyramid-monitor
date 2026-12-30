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
| `blocked` | Blocked nodes in the current native status. Unavailable if a shortened reply does not say how many. |
| `released` | Explicit release evidence for the current candidate. A completed plan alone cannot supply this value. |
| `current_proof`, `linked_revision` | Current candidate evidence supplied by an authority and matched to worktree, branch, commit, plan, revision, version and context. A match carries no approval decision. |
| `criteria_bp` | Primary executable nodes declaring at least one acceptance criterion divided by all such nodes. Criteria text stays local. |
| `coverage_required`, `threshold_bp` | 1 if the plan or repository requires a minimum, 0 if the plan switched it off. Unavailable if neither says anything or the runtime cannot tell. The minimum, if there is one. |
| `coverage_bp`, `covered_lines`, `total_lines` | Covered units divided by applicable units, from a completed measurement of the present sources. A stale, failed, skipped or damaged measurement gives no number, even if its report contained one. |
| `coverage_audit` | 1 if the recorded coverage audit passed and 0 if it failed. Unavailable if the last audit recorded no coverage, such as one by an older release, or if its writer is unknown. |
| `proofs_current`, `proofs_stale`, `proofs_missing`, `evidence_bp` | Primary nodes that need evidence, by the runtime's own check of their proof against the present sources. The first count divided by all three. |
| `submissions`, `reopened` | Published implementation and reopen events, including repeated occurrences under distinct IDs. |
| `pending`, `passed`, `failed` | Published audit occurrences across the plan's history. A pending review is a separate outcome. These counts do not describe current readiness. |
| `first_pass_bp` | Distinct subjects whose first definitive review passed divided by all subjects with a definitive review. Pending events and later decisions are omitted. |
| `rework_bp` | Distinct submitted subjects subsequently reopened divided by all distinct submitted subjects. Unlinked reopens are omitted. |
| `attempts.ROLE`, `success_bp.ROLE` | Explicit agent attempts and success among decisive outcomes for planner, executor, tester, advisor or auditor. Preserve independent verification separately from checking. |
| `unmapped_agents`, `automated_checks` | Explicit unknown-role attempts and deterministic checks remain separate. Lifecycle activity provides neither a reviewer identity nor a model invocation. |
| `wall_ms` | Union of closed task intervals from take, resume or expired-lease reclamation to pause, block, release or submission. A revision boundary, restoration, publication gap or unbound transition breaks the interval. Sum submillisecond fractions before rounding down. |
| `model_ms` | Sum of explicit agent durations only, including concurrent attempts. Missing samples reduce completeness. |

Rates retain the numerator, denominator, sample count and omitted count.
The integer `_bp` value uses basis points rounded down. An empty denominator
has a null value. Counts of observed events include zero only for an available
history. The engine rejects mixed registrations, conflicting IDs, conflicting
versions and future observations before calculating results.

What is required, what the present sources measure and what an audit decided
are three separate facts. A later measurement above the minimum does not undo
a failed audit, and a passed audit says nothing about edited sources. None of
them sets `current_proof`, `linked_revision` or `released`. `CoverageGate`
repeats only the runtime's verdict on the present sources.

| `CoverageGate` | Runtime's reason |
| --- | --- |
| `passed`, `failed` | `passed` and `below_minimum`, both from a completed measurement |
| `not_applicable` | `no_applicable_lines` |
| `stale` | `stale`. The sources changed after the measurement. |
| `disabled` | `off`. Only an explicit choice in the plan. |
| `unconfirmed` | Anything else, including a runtime without this report, a missing or broken measurement, a plan below the repository's minimum and a reason this version does not know. |

Pyramid Task 5.3 and 5.4 publish one event per graph version. For nonempty history,
`MissingVersions` counts gaps through the current version after deduplication.
A gap makes observed subtotals partial and event counts without samples
unavailable. Only definitive reviews from the continuous prefix can prove a
first decision. Each metric's omitted count covers observed records excluded
by its own rule. Native progress and current proof remain independent.
An explicitly empty history has known zero event counts. A nil history
supplies no event metrics, including when all event kinds are unsupported.

The [Pyramid reader](../../adapter/pyramid/) exposes native progress, criteria presence, blocked work,
observed Git revision and lifecycle events. Coverage and proof freshness
come from builds that [answer with a snapshot](../../adapter/pyramid/README.md#one-snapshot-per-poll).
A commit at read time cannot link historical audits to the current source.
Release, model durations and independent role verdicts require additional
explicit evidence.
