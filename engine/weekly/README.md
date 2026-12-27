# Weekly reports

Run a report for one [authorized registration](../../internal/service/) with
the service running. The scheduler needs the same private home as the daemon.
It does not need Orca. Supply a fixed UTC cutoff and an explicit IANA zone.

```sh
bin/monitor report -worktree "$id" -as-of 2026-03-09T05:00:00Z \
  -zone America/New_York -format both
```

Without dates the CLI selects the preceding complete Monday-to-Monday week
in the chosen zone. Use `-start YYYY-MM-DD` to select seven local dates, or
also set `-end YYYY-MM-DD` for another interval. Start is inclusive, end is
exclusive and the event cutoff is inclusive. The interval follows local
calendar dates through daylight saving changes.

For a scheduled run, pass the job's UTC timestamp as `-as-of` and retain
stdout in a private location. The command writes no project or report files,
starts no GUI and sends nothing to external services. A failed request exits
nonzero. Retry a concurrent publication with the same cutoff. A replay of an
exact saved capture is reproducible even after the service has refreshed.

## Output

The default `-format json` emits one `monitor-weekly-report-v1` object.
Select `-format markdown` for the readable report or `-format both` for a
single JSON object with a `markdown` field generated from that same reading.
The CLI sends one v1 `monitor.report` request and verifies the returned
registration, calendar window and UTC cutoff before displaying any values.
The [JSON schema](result.schema.json) includes the selected `window`, `start_utc`, `end_utc`, `as_of`,
`freshness`, `empty`, `incomplete`, `status_observed_at`, `observed_git_head`
and a fixed set of numeric `metrics`. JSON omits private keys, cursors,
paths, branches, task text and user-supplied labels.

Each metric has a state and a value. `known` can include zero. `partial`
retains an observed subtotal and its reason. `unavailable` carries a null
value and its reason. Flags use 0 and 1. Basis points use 10,000 for 100%.

| Group | Meaning |
| --- | --- |
| `events` and `window.*` | Unique dated observations in the interval. A quiet interval is empty. A missing baseline, absent current poll, early cutoff, gap, exclusion, stale poll or incomplete evidence can also mark it incomplete. Optional evidence such as coverage has its own availability. |
| `history.*` | Earlier events establish a baseline. `outside_current` counts interval workflow events absent from the current chain, including previous plans and superseded branches. It is unknown without a current publication. Rejected observations are for the saved history as a whole. |
| `activity.*` | Tasks use plan ID and task ID. A delivered task had at least one implementation submission. Submission and reopen counts include repeat attempts. Reworked tasks are distinct tasks reopened after a submission, even one before the interval. |
| `qa.*` and `audit.*` | QA attempts use source and explicit attempt ID. Pass, fail and skip count individual JUnit results across attempts. Audit counts are recorded decisions during the interval. |
| `current.*` | [Quality](../quality/) derives progress and blocked nodes from the independent status at or before the cutoff. Later polls cannot answer earlier status questions. Epoch milliseconds identify the poll. If available, the observed Git HEAD is the first 12 hexadecimal digits of the validated object ID, carried in `git_head_48`. Historical approvals do not establish proof or release for HEAD. |
| `usage.*` | [Usage](../usage/) reconciles request deltas with cumulative turns. Stage and role are alternative breakdowns of the same total. Keep estimates, documents and measured tokens separate. Without an authenticated active plan, host totals can remain available while workflow attribution is withheld. |

## Private offline replay

Pass `-input FILE` or `-input -` for standard input. This mode reads only the
specified capture. It needs no service, registration database or account.
Select the same worktree ID as the capture. Use a trusted local fixture or
authorized export and keep the capture private.

```sh
bin/monitor report -input testdata/weekly/week.json \
  -worktree PRIVATE-WORKTREE -as-of 2026-03-09T05:00:00Z \
  -zone America/New_York -start 2026-03-02 -end 2026-03-09 -format markdown
```

[The fixture](../../testdata/weekly/week.json) demonstrates the [input format](input.schema.json).

- `schema` is `monitor-weekly-input-v1`. `worktree_id` selects one registration.
  `observations` is an array of [v1 records](../../protocol/v1/observation.schema.json)
  bound to that registration. Include earlier events and request deltas for
  baseline and reconciliation. Identical occurrences count once. A conflict
  in immutable data fails the replay.
- Optional `current` supplies a trusted native status with the same worktree
  ID, plan ID, revision, graph version, context ID, UTC observation time,
  freshness, progress counts and the IDs of the exact current native event
  chain. Optional `git_head` is a full lowercase Git object ID.
- Optional `workflow_roles` maps explicit `pyramid.usage` occurrence IDs to
  recorded `plan`, `execute`, `check` or `advise` roles. Omit unavailable links.
  A stage or nearby timestamp cannot identify a persona.
- Captures and saved history are bounded to 65,536 observations and 32 MiB.
  Oversize or inconsistent evidence fails the request. Native receipt joins
  stay private in memory. A history-only daemon lacks that side information
  and current status. Undated receipts can support attribution by the cutoff
  but never contribute a dated receipt count.

### Independent check

New York's March 2–9, 2026 week runs from 05:00 UTC to 04:00 UTC, 167 hours.
Of 23 rows, two repeat IDs, one predates Monday and one is at the exclusive
end. The remaining 19 are ten workflow events, four test results and five
usage records. Two plans each submitted A. The active plan submitted it
twice and touched B, giving three tasks, two delivered and three submissions.
Two QA attempts produced two passes, a failure and a skip. One audit was
pending, one failed and one passed. The current status independently reports
one blocked node, one implementation and zero verified tasks. A single
block event can leave several nodes blocked in the current dependency graph.

The two request deltas add to 140 tokens (80 + 20 and 30 + 10). The turn
confirms 110 input plus 30 output. The estimate is 120 (100 + 20). The
explicit launch joins both values to stage `test` and role `check`. Retry
ordinals are absent. Compare [JSON](../../testdata/weekly/week.expected.json)
and [Markdown](../../testdata/weekly/week.expected.md) with the
[CLI and Unix socket assertions](../../cmd/monitor/report_test.go).
