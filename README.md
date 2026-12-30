# Pyramid Monitor

Monitor several authorized worktrees with a per-user daemon. The CLI and
desktop clients share one snapshot per worktree over a local Unix socket.
The analysis engine also accepts offline observations and JUnit XML.

[Delivery board](https://github.com/users/KMerdan/projects/4/views/5) · [Ready work](https://github.com/users/KMerdan/projects/4/views/3) · [Issues](https://github.com/KMerdan/pyramid-monitor/issues)

## Local integrations

- [Read Pyramid Task 5.3.0 or 5.4.0](adapter/pyramid/) with a trusted runtime and bounded queries, or one query where the build answers with a snapshot.
- [Register an authorized worktree](internal/store/) and persist its history in a private SQLite database.
- [Measure authorized Codex, Claude Code and OpenCode history](adapter/history/) with or without Pyramid.
- [Collect optional Codex counters](adapter/codex/) with explicit account selection and a separate trust step.
- [Stream a local snapshot](internal/service/) from the [shared scheduler](internal/refresh/).
- Inspect [quality and progress](engine/quality/) and [usage attribution](engine/usage/).
- [Generate weekly reports](engine/weekly/) as JSON or Markdown with a fixed UTC cutoff.
- [Replay JUnit reports](adapter/junit/) independently of Git, Pyramid and Orca.

## Run the example

Use Go 1.25 or newer. The daemon and its CLI use the pinned pure-Go SQLite
driver and system packages in `go.mod`. Run `go mod download` to populate
a fresh cache before running all checks offline. The standalone JUnit command
uses only the standard library and the local Go module.
All four commands build without cgo. Verification with the race detector
requires cgo and a C compiler on a supported host.

```sh
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/monitor ./cmd/monitor
CGO_ENABLED=0 go build -trimpath -o bin/monitord ./cmd/monitord
bin/monitord check
bin/monitor analyze -input testdata/day.json \
  -zone America/New_York -start 2026-03-08 -end 2026-03-09 \
  -as-of 2026-03-08T20:00:00Z
```

`monitor analyze` accepts a file or `-` for standard input. It emits a single
JSON result on standard output. A malformed fixture or an inconsistent event
produces a diagnostic on standard error and exits with code 1. The command
does not start a service, discover repositories or write state.

`monitord check` verifies the engine in memory and exits. For live results
follow the [registration and collector setup](internal/service/README.md).
The service runs in the foreground by default. For optional macOS login
startup, use the [per-user package](packaging/macos/). Only an explicit
`monitorctl install` creates a LaunchAgent. Each worktree still requires
authorization. Clients can opt into v1.1 [snapshot details](protocol/insights/)
for workflow, quality and usage. The CLI keeps the v1.0 baseline.

See [end-to-end measurements](qualification/) for the multi-worktree
workload, budgets, limitations and measured regressions.

## Reproduce the result

The [synthetic fixture](testdata/day.json) covers a 23-hour New York day.
Local midnight on March 8 falls at 05:00 UTC. The next midnight falls at
04:00 UTC. The fixed clock cuts off observations after 20:00 UTC.

| Input rows | How to count them |
| --- | --- |
| 1 | Before the inclusive start. Exclude. |
| 2 and 4 | Same source and event ID. Count one task start and one duplicate. |
| 3 and 5 | Two CI passes. The first shares an ID with a different source. |
| 6 | Exactly at the cutoff. Count one task completion. |
| 7 and 8 | After the cutoff. Exclude. Row 8 also reaches the exclusive end. |

This gives **4 distinct events and 1 duplicate**. Compare the full result with
[the hand-calculated output](testdata/day.expected.json). The
[conflict fixture](testdata/conflict.json) must fail without producing a result.

## Analysis contracts

These are the internal engine and offline fixture formats. An adapter maps the
client protocol or source-specific evidence into these normalized values.

| Field | Meaning |
| --- | --- |
| `schema` | `monitor-analysis-input-v1` on input and `monitor-analysis-result-v1` on output. |
| `worktree_id` | One opaque binding per batch. The caller verifies and separates worktrees before analysis. |
| `observations` | Required array. An empty array gives zero events. |
| `source`, `id`, `type` | Opaque source key, occurrence ID and event kind. All identifiers, including the binding, use 1–256 ASCII letters, digits, periods, underscores, colons or hyphens. |
| `time` | Source event time in UTC RFC3339, ending in `Z`, with up to nine fractional digits. |
| `as_of`, `time_zone`, `start`, `end` | Fixed UTC clock, explicit IANA zone and the resolved UTC boundaries of the requested local dates. The start and clock cutoff are inclusive. The end is exclusive. |
| `event_count`, `counts_by_type`, `duplicate_count` | Unique events, their breakdown by event kind and repeated occurrences excluded within the window. |

A repeated `(source, id)` must have the same kind and instant throughout a
batch. Any conflict invalidates the batch, even outside the requested window.
Genuine retries have distinct IDs. The input is bounded to 1 MiB of UTF-8
JSON. Unknown and repeated fields are rejected. For reproducible calendar
boundaries, use the same time zone rules across machines.

## Ownership

| Component | Responsibility |
| --- | --- |
| [engine](engine/) | Analyze caller-supplied, versioned observations and an explicit clock and interval. Keep host discovery, storage, source I/O and network access outside this package. |
| [internal/offline](internal/offline/) | Decode and validate the normalized fixture format. |
| [monitor](cmd/monitor/) | Parse CLI arguments, load time zone rules, read input and serialize results. |
| [monitord](cmd/monitord/) | Register worktrees, schedule authorized collectors, persist observations and serve scoped snapshots. |

[Pyramid Task](https://github.com/KMerdan/pyramid-task) owns its full workflow,
estimates, evidence, native tools and verdicts. Monitor cannot launch agents,
run project tests or write a task verdict. The [Orca client](https://github.com/KMerdan/pyramid-monitor-orca)
consumes scoped analysis responses. Event counts measure activity only.
They cannot establish model usage, test coverage or acceptance.

## Verify

Run `sh scripts/verify.sh` from the repository root. The macOS and Linux CI
jobs run this same script. It checks formatting and engine imports, runs vet,
unit and race tests, builds all three commands, compares file and stdin replays,
and checks that rejected input leaves the fixture directory unchanged.

Use synthetic fixtures and independent expected values. Keep source data,
project directories, credentials and conversation content out of commits.

## License

Pyramid Monitor is licensed under the [Apache License, Version 2.0](LICENSE).
