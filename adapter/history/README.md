# Local agent usage

Monitor can measure worktree activity before a plan exists. The Orca
sidebar gets the same scoped totals as any other v1 client. It needs no
account permissions. There is no automatic enrollment.

## Select sources

Use an existing [registration](../../internal/service/README.md). Pass only
paths you approve for **all** grants in this daemon. For example, to read
ordinary sessions for one selected Codex account, start the built service
with the actual absolute path to that account's sessions directory.

```sh
bin/monitord serve -grant "$id=$root" -codex-sessions "$approved_sessions"
```

| Option | Scope |
| --- | --- |
| `-codex-sessions DIR` | Codex JSONL. Select a sessions directory or a separate archived sessions directory. |
| `-claude-projects DIR` | Claude Code JSONL under an approved projects directory or a single project directory. |
| `-opencode-db FILE` | Read-only OpenCode SQLite. Supports session/message and session_v2/session_message tables. |
| `-codex-home DIR` | Existing [temporary worker hook](../codex/) ledger for one account. This does not authorize transcript access. |
| `-runtime DIR -python FILE -checkpoints DIR -receipts` | Optional existing [Pyramid reader](../pyramid/) and current-plan evidence. |
| `-activity DIR` | Optional addition to `-runtime`. Totals of the model requests that Pyramid Task recorded for the current plan. They carry no tokens and are never added to the figures below. |

The first three flags can be repeated for distinct sources. They also
work with the service manager's install/configure arguments. To stop
reading a source, omit its flag when restarting or reconfiguring. Stop
the previous service before starting another instance.

Approve only trusted, user-owned, canonical paths outside the worktrees.
Pass a narrow directory. All matching JSONL files below it are accessible
to the process, including records for other projects. The parser reads
lines containing conversation data to extract usage metadata. Only exact
registered working directories contribute. No parent, sibling, time or
branch-name matching is attempted. Path reuse in old logs cannot prove
which checkout occupied that path at the time. OpenCode queries select
usage fields, IDs, model, time and directory. The database is opened
read-only. SQLite may use its ordinary shared-memory coordination files.

The shared in-memory index keeps file signatures, count records and
opaque keys. Text, raw model names, filenames and account IDs stay out of
client responses. Transcript imports are never written to Monitor's
database. Removing a source removes its history from future live reports.
Revocation drops cached rows for the withdrawn worktree. Separately
authorized hook and native history keep their existing storage policies.

## Read the figures

- Measured tokens equal input plus output. Codex already includes cached
  input and reasoning output. Claude and OpenCode separate cache reads
  and writes from fresh input. OpenCode reports reasoning separately.
  Missing subsets remain unknown. Provider billing can differ from the observed counters.
- Codex uses the last reported delta. An unchanged cumulative count
  suppresses a replay unless there is a different explicit event ID.
  Copies with the same turn and occurrence key count once. Without turn
  IDs, older logs cannot be reliably matched across session IDs.
- Claude messages use their final usage reading across content blocks.
  OpenCode counts assistant messages, excluding inherited V2 fork rows.
- If a Codex turn also has hook requests, those requests supply the
  measured subtotal. Compare inputs, outputs and available cache and
  reasoning subsets. Disagreement makes the turn partial and unassigned.
  Do not combine amounts from unmatched copies of the same source.
- A unique Codex session and turn can join an accepted Pyramid receipt.
  Exact model keys must agree when both are available. Missing links,
  other plans and disputed turns stay in the worktree total. Claude Code
  and OpenCode history currently have no verified Pyramid turn join. They
  contribute to provider, model family and session views. Estimates and
  documents stay separate from all measured counters.

Live snapshots and live weekly reports use the same reconciled selection.
The latter apply the requested interval and cutoff. Added v1 metric keys
include `pyramid_tokens`, `unassigned_tokens`, `input_tokens`, `output_tokens`,
`cached_input_tokens`, `reasoning_output_tokens`, `provider.*` and `model.*`.
The live snapshot's `history.*`, `meter.codex` and `meter.receipts` indicate
selected sources. They do not prove full coverage. A measured zero is
different from a missing count.

## Limits and checks

The default scheduler reconciles every five seconds. Unchanged files
reuse parsed rows. Appends and replacements reparse the changed file.
Changes to SQLite or its WAL refresh that database. Restart rebuilds the
index. Select at most 16 sources. The inventory visits up to 32,768
entries, 12 nested levels, 512 MiB per JSONL file, 4 MiB per line,
250,000 database rows per source and 60,000 accepted rows across sources
before deduplication. Incomplete reads, rejected files and limits flag
partial coverage. Use narrower selections for larger histories. Existing
weekly report limits still apply.

Run `go test -race -count=1 ./adapter/history ./adapter/pyramid ./internal/live`.
The tests use disposable transcript trees, both database layouts and an
independently hashed 5.3 receipt. A 100-token Codex turn and a 35-token
Claude message produce 135 observed in both snapshot and report. Another
fixture matches 100 of 140 to audit. Changing the model keeps 140 observed
and leaves all 140 unassigned.
