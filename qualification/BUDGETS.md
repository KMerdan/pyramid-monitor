# Six-worktree qualification budgets

Freeze these limits in Git before the first run. A failed limit remains a
failure in the report. Include raw, redacted samples and all comparison
regressions, including those within budget. The limits target a local
macOS development machine on AC power, without requiring an idle host.

| Measure | Monitor acceptance limit |
| --- | --- |
| Cold launch to current client snapshot | P50 ≤ 3 s, P95 ≤ 4 s |
| Committed change to current client snapshot, six concurrent publications | P50 ≤ 2 s, P95 ≤ 4 s |
| Cache-only round trip over an established local session | P95 ≤ 250 ms |
| Idle host CPU with all readers attached | ≤ 3% of one logical CPU over at least 10 s |
| Idle resources | RSS ≤ 128 MiB, ≤ 256 open descriptors and ≤ 128 goroutines, zero Python launches |
| Retention | ≤ 16 MiB of private Monitor files at rest, excluding the source projects and test logs |
| Recovery | All affected readers current within 8 s of a dropped publication hint, within 8 s of relaunch and within 8 s of the last burst commit |
| Isolation | Each healthy project advances within 4 s while a source is delayed by at least 2 s and a client stops consuming |
| Sharing | One native computation per worktree per stable generation, at most five Python processes each for the active continuation fixture |
| Backlog | At most three concurrent refreshes, six queued worktrees, eight pending requests per connection and one pending change per subscription |
| Correctness | Zero cross-worktree replies, unexpected wrong final results, missing durable events or double-counted replays. No unexplained lost stable publications. |

## Procedure

- Run the prior read-only Orca worker and Monitor separately on equivalent
  disposable Git worktrees using the same trusted Pyramid Task 5.3.0
  interpreter and example plan. Start each plan with one working claim.
  Keep eight simultaneous readers for six worktrees, three on the first
  and one on each remaining worktree. Use no account, hooks or live data.
- Measure four fresh observer launches per implementation and four steady
  waves alternating block and clear on all six. Count the last correct
  reader per worktree, giving 24 cold and 24 steady samples per observer.
  Cold means a new observer process with no in-memory snapshots. Exclude
  fixture creation, enrollment and compilation. Do not flush OS caches.
  The last cold round warms steady measurements. No samples are discarded.
- Start the steady clock at the atomic head change, bracketed by a monotonic
  observer. Stop at a decoded, current, correctly scoped result with the
  expected blocked count. Report resolution and any fallback or missed
  hints. For each series sort raw durations and take the one-based rank
  `ceil(n × p / 100)`. A missing response fails that series.
- Measure the idle interval with no source mutations. Compare host CPU,
  RSS, descriptors, retained bytes, language runtime concurrency where
  applicable and exact native Python launch counts. Keep cache-only IPC,
  the stopped client, high-volume stream, duplicate delivery, delayed
  source, missed notifications and forced process restart separate from
  the matched cold and steady comparison. Use a bounded run and explain
  the baseline's host substitution and unsupported measures.
