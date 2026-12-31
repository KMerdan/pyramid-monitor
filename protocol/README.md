# Local Monitor contract v1.0

Use [observation.schema.json](v1/observation.schema.json) for adapter output and
[rpc.schema.json](v1/rpc.schema.json) for a single client message. The two
Draft 2020-12 schemas are self-contained. Neither changes an upstream file format.
Both have synthetic [examples](v1/examples). This package defines the interface
and frame codec. Service registration, storage and socket handling ship separately.

## Observations

An adapter assigns an opaque `worktree_id` to one registered source scope.
For CI this can be a logical registration without a checkout. Never derive access
from the identifier. Check the caller's actual registered scope before every read,
replay or subscription. Revoke subscriptions on loss of access.

| Field | Rule |
| --- | --- |
| `source`, `id` | Stable within the binding. Deduplicate by (worktree_id, source, id). A retransmission retains the ID, a real retry gets a distinct ID. |
| `time`, `observed_at` | Source occurrence and local observation time respectively. Use UTC RFC3339 with uppercase Z and up to nine fractional digits. Group by occurrence time. |
| `type`, `data` | Stable event kind and allowlisted evidence summary. An absent counter is unknown. |
| `provenance` | Adapter, published/measured/estimated basis, optional opaque attempt and evidence references. Never infer an attempt from timestamps. |
| `freshness` | Last check of the source. A stale snapshot can retain a historical result without asserting current readiness. |
| `pyramid` | Include the entire committed context for Pyramid records that have one. Omit it for CI. Read independent checkpoints and proof freshness separately. |

A later observation of the same immutable event may change `observed_at` or
`freshness`. Conflicting kind, occurrence, evidence or context requires reconciliation.
Never overwrite the original evidence or count a conflicting duplicate as another
attempt. The engine's offline format projects the four fields `source`, `id`,
`type` and `time` **after** validating and separating bindings. Drop no evidence
needed for attribution before reconciling the source.

A sender must use opaque, non-sensitive identifiers. Keep absolute paths, raw session
IDs, transcripts, executable arguments, authentication material and mutation guards
out of keys as well as values and diagnostics. Only emit recognized fields.

### Dated test summaries

The private observation source `pyramid.tests` uses type
`pyramid.test.summary`. Its data contains a scoped SHA-256 run digest, a
positive attempt number and all three counts (`passed`, `failed`, `skipped`).
The occurrence ID is the digest, a period and the decimal attempt. The
adapter retains neither the original run ID nor a report path in this
record. A timestamp after the observation clock is invalid.

- `pyramid` with basis `published` supplies a verified supplement linked to a
  committed coverage event by digest and occurrence time. Each event
  represents one attempt.
- `junit` or `vitest` with basis `measured` supplies an independently
  imported test attempt with its own completion time.

[Weekly reports](../engine/weekly/) publish numeric groups `core_qa.*` and
`measured_qa.*` only for sources with observations in the interval.
`qa.*` retains the published JUnit CI counts. No group changes the gate.

## Wire format

The client opens a per-user local stream. Frame each message as a 4-byte unsigned
big-endian body length followed by exactly that many UTF-8 bytes. Allow 1–262144
bytes per body, one JSON object and at most 32 nested containers. Reject batches,
duplicate object keys (including escaped spellings), invalid UTF-8 and appended
values. The JSONL examples contain one **body** per line. Do not send line delimiters
or a byte-order mark. Serialize writes per connection. Set deadlines in the transport.
Read an entire frame before interpreting it. Close on truncation, invalid length or
write failure. A clean EOF at the start of a header is a normal disconnect.

[frame.go](frame.go) enforces framing and JSON structure only. Apply schema,
negotiation, request correlation and scope checks at the endpoint. Keep at most
one outstanding request per nonempty string ID per connection. Never accept the
same response twice. Notifications have no ID and receive no response.

## Request flow

1. Start with `monitor.hello` and the highest supported major/minor. Match major 1,
   choose the lower minor, and obey advertised capability names. An incompatible
   major returns `unsupported_version` and ends the session. Ignore unknown
   capability names and optional boolean flags in `extensions`. Adding a required
   field or changing a field's meaning requires a new major.
2. `monitor.snapshot` returns one worktree's committed view and an opaque cursor
   atomically. Bind each response to its request ID, expected result kind,
   worktree and local workspace generation. Never order cursor strings or reuse
   them across registrations.
3. `monitor.subscribe` takes `after` from that snapshot. Register the stream and
   cover all later publications in the same operation. Acknowledge with
   `subscribed` and a connection-local subscription ID **before** sending any
   notifications. An update between the read and subscription must produce a
   change hint or explicit resynchronization. Repeating a hint is harmless.
4. `monitor.changed` invalidates the view. Fetch the latest snapshot, coalescing
   bursts and repeating the read if a newer hint arrived while it was in flight.
   Keep queues bounded. `monitor.resync` retires the subscription. On overflow,
   reset or expired cursor, reread a full snapshot and subscribe from its cursor.
   On reconnect negotiate again and resume from the last applied snapshot cursor.
5. `monitor.unsubscribe` retires one handle in its scope. Drop any late reply from
   a retired binding, including a rapid A → B → A switch. `monitor.cancel` is a
   best-effort notification naming an outstanding request. The original request
   gets exactly one terminal reply, either the completed result or `cancelled`.
6. `monitor.report` uses a fixed `as_of` cutoff and a half-open interval of local
   calendar dates [start, end) in an explicit IANA zone. Validate the zone and
   nonempty interval, including DST changes. Echo both window and cutoff.

An available count has state `known`, including a measured zero. A `partial`
quantity includes its known subtotal and a reason. An `unavailable` quantity
has a null value and a reason. Keep measured and estimated series separate.
Older clients skip unknown metric names. Receipt and event counts do not establish
model usage or an audit verdict.

The optional flag `core.recovery_required` in `extensions` says that the owning
tool left a change unfinished and only its owner can complete it. Show it at
most as an explanation beside the old values. It never offers a repair. A
sender sets it only on a `stale` snapshot, while the source itself reports the
interruption. A busy, locked or denied source, a scope without any earlier
reading, a report and a `current` snapshot never carry it. See the
[interrupted change](v1/examples/interrupted.jsonl). Setting and clearing it
each publish a new cursor.

## Measurements and missing values

A server can add metric names without a new version. It never changes the
meaning of a name and adds no state or reason. Skip unknown names and treat an
absent name as unknown. The [example](v1/examples/measured.jsonl) shows a
measured, an edited, an unreadable and an unsupported source in turn. It is
also valid under the schema of the first v1 release.

| Name | Value | Unavailable |
| --- | --- | --- |
| `coverage_required` | 1 if the plan or repository requires a minimum, 0 if the plan switched it off | Neither says anything (`no_evidence`) or the runtime cannot tell (`unsupported`) |
| `threshold_bp` | The required minimum | None is set, or as above |
| `coverage_bp`, `covered_lines`, `total_lines` | A completed measurement of exactly the present sources | Never measured (`no_evidence`), edited since or no valid result (`incomplete`), plan below the repository's minimum (`conflict`), no such report (`not_collected` for the ratio, `unsupported` for the lines) |
| `coverage_audit` | 1 if the recorded coverage audit passed, 0 if it failed | The last audit recorded no coverage (`no_evidence`), unknown writer or no such report (`unsupported`) |
| `proofs_current`, `proofs_stale`, `proofs_missing`, `evidence_bp` | Nodes that need evidence by freshness of their proof, and the share of current ones | The list was cut (`incomplete`), or the plan or runtime binds no evidence to its sources (`unsupported`) |
| `model_attempts`, `model_results`, `model_unlinked` | Recorded model requests of this plan, accepted results, and accepted results without a recorded request | Source not selected (`not_collected`), nothing recorded (`no_evidence`), unreadable (`incomplete`), no such counts (`unsupported`) |
| `worker.turns`, `worker.total_tokens`, `worker.input_tokens`, `worker.cached_input_tokens`, `worker.output_tokens`, `worker.reasoning_output_tokens` | Optional plan subtotal from completed single-turn Codex workers in the private activity store. Cached and reasoning counts are subsets of input and output. A client can show this subtotal when request counters are absent. Never add it to `measured_tokens` or use it for a weekly window. | Absent without a complete measurement. Partial for truncated or incomplete attempts, including measured zeros. |
| `holds`, `conflicts` | Tasks explicitly put on hold, and pairs that must not run together | The reply has no such list (`unsupported`) |
| `read.snapshot` | 1 if a single reply described the state, 0 if several queries on one publication did | |

- A requirement, the present measurement and a past audit are independent.
  Show them side by side and derive none from another. `insights.gate` repeats
  the runtime's verdict on the present sources. It is `failed` only below the
  minimum, `disabled` only by an explicit choice and `unavailable` for every
  missing, broken or unknown answer. `insights.audit` stays history. It can
  say `passed` while `coverage_audit` is unavailable, namely if an older
  release passed the gate or the minimum came later.
- A cut list still has a known total if the runtime counted the rest. Without
  that count the value is `partial`, or unavailable if no row was left. A
  positive `ready` beside the action `waiting` means that the reply left out
  how to start those tasks. The blocker `unknown` means that something is
  blocked for a reason the reply does not give.
- A `stale` reading loses every value that held only for the files of that
  moment, namely `coverage_bp`, `covered_lines`, `total_lines`, `evidence_bp`
  and `proofs_*`. A requirement, an audit and a count stay with their old time.
- A model request is not a cost. Unlinked results get no estimated amount.

## Error behavior

| Code | Meaning | Client action |
| --- | --- | --- |
| -32700, -32600 | Malformed JSON or invalid request | Discard the message. A null ID is permitted only when the request cannot be identified. |
| -32601, -32602 | Unknown method or invalid parameters | Check advertised capabilities and the request schema. |
| -32603, -32006 | Internal error or temporarily unavailable | Nothing can be confirmed, so clear earlier values. Keep the ID and retry with bounded backoff. |
| -32001 | Unsupported protocol version | Stop and report the mismatch. |
| -32002 | Scope denied | Clear the view and revoke the subscription. |
| -32003 | Resync required | Request a new snapshot before subscribing. |
| -32004 | Cancelled | Retire the request. |
| -32005 | Duplicate outstanding ID | Stop using the ambiguous connection and negotiate again. |

Use the fixed error names in the schema instead of forwarding host messages.
See [normal delivery](v1/examples/orca.jsonl), [recovery](v1/examples/recovery.jsonl),
[version mismatch](v1/examples/unsupported.jsonl) and [standalone CI](v1/examples/ci.jsonl).
The CI input has two attempts in A, one replay in A, and one event in B with the
same source ID. Expect two unique events in A and one in B.

## Verify

From the repository root, use Go 1.25+ and a Python 3.10+ test environment with
`jsonschema>=4.26,<5`. Python is used only by the independent schema verifier.
The Go package uses only the standard library.

```sh
GO111MODULE=off go vet ./protocol/...
GO111MODULE=off go test -race ./protocol/...
python3 -B protocol/test_contract.py -v
(cd protocol/v1/examples && shasum -a 256 -c SHA256SUMS)
```

The Go tests run offline, including before the engine module lands. They replay
single-byte and combined-frame input. The Python client independently validates
the schemas, message sequence, error cases, project boundaries and resubscription.

## Optional v1.1 snapshot details

Offer minor 1 or greater and require the negotiated `insights` capability
before accepting the optional `insights` object on a current snapshot.
Version 1.0 peers and reports retain the original shape. During stale
delivery discard recommendations and current proof. All detail belongs
to the same scope and cursor as the metrics.

- `plan` and task references are display labels or local aliases. The native
  reader preserves only `PLAN`, `TASK`, `RESEARCH` and `GATE` followed by a
  dash and one to ten digits. Other references receive a scoped alias.
  `branch` and `commit` are twelve-hex references at observation time.
  They cannot link an old verdict to current source. A client can match
  its already known local branch to the prefix of SHA-256 of the Git HEAD
  symbolic reference. No branch names travel over the socket.
- `action` describes the observed frontier. A saved handoff, its optional
  categorized next step and any authorized role or deadline are historical.
  Use `paused` when a task is paused without a current source comparison.
  A `resume` action requires a saved handoff for that same task and a
  `current` source comparison. Core 5.3.0 and 5.4.0 report this check as unknown.
  A conflict names a task related to the selected task.
- `audit` is the latest observed audit in publication order, including when
  there are gaps. A positive `missing_versions` metric counts gaps in the
  observed plan history. Only independent evidence can establish the current
  `gate`, verification or `joint` status.
- `events` carries up to five recent scoped changes. `series` provides
  separate phase, role and per-snapshot session views. Never add series
  to another dimension, estimates or retained-document counts. Omitted
  amounts are unavailable. Zero is explicit. Session numbers are positions
  within this snapshot only. `hiddenSessions` counts sessions beyond 16.
  `unclassified` includes unresolved work. Only a role with explicit outcome
  evidence can carry a success numerator and sample denominator. Send both
  together only when the denominator is positive. `omitted` counts observed
  attempts excluded from that denominator. `partial` survives the merge of
  incomplete outcome history with token measurements.
- `unassigned_tokens.shared_turn` and `unassigned_tokens.foreign_plan`
  break down measured local tokens whose turn has multiple owners or
  a link to another plan. They are optional subsets of `unassigned_tokens`.
  Other reasons can leave the breakdown incomplete.
- `implemented` uses `executable` as its denominator, `verified` uses `primary`.
  `declared` is criteria presence. `recorded_passes` over `gates` is history.
  Ratios use basis points. `scope` and `proof` belong to the present line
  coverage, see [measurements](#measurements-and-missing-values). `proof` is
  the start of the runtime's own evidence reference and only set together with
  a completed measurement. `qa_passed`, `qa_failed` and `qa_skipped` require
  a current, matching Core coverage report. Independent imports cannot
  supply them. `tracing_bp` remains reserved.

### Local plan navigation

A v1.1 client can request `details: true` in `monitor.snapshot` after the
server advertises both `insights` and `plan_details`. Without that request
the response stays unchanged. Only a current, authorized snapshot can
carry `result.plan`. It is distinct from `result.insights.plan`, the
short display reference. Store neither display data nor inspection replies
in the observation log, notifications or report exports.

A client can request `measurements: true` with `details: true` when the
server also advertises `measurements`. This adds only `plan.measurements` to
a current snapshot. Its `runs` list contains up to 32 independent report
summaries for the current plan context, revision, graph version and Git commit, most
recent first. Each run has one retained attempt and may give test counts,
line coverage or both. Show the report time and scope. A Git commit does
not identify uncommitted edits. The samples identify at most 20 uncovered
lines per report. A changed-line report also identifies its Git base.

`history` has up to 128 task-local test rounds extracted from referenced
proof logs. Their sequence is local to the task. `partial` flags incomplete
history. `issue` indicates stale or invalid input or a frame size limit.
Do not total retries, infer a current verdict, or modify the gate using
either source. These fields share the directory's privacy restrictions.

The local directory includes readable titles, criteria, evidence descriptions,
relative write declarations, primary-node dependencies, node states and up to
512 recent events in publication order. References use worktree-scoped aliases.
Plan text is private and untrusted. Render it as text and never interpret
it as a command. A partial proof list can give visible counts but cannot
establish completeness. If a directory would overflow the frame, `counts`
retains criterion and evidence totals in order. A selection retrieves the
definition separately. `plan_omitted` explains when even the directory
does not fit or the runtime cannot supply it.

When `inspect` is advertised, `monitor.inspect` accepts the same
`worktree_id`, the current cursor in `after` and a `selection` of
`node:<reference>`, `handoff:<reference>`, `frontier` or `locked`.
Only the authorized worktree can resolve the reference. The response
echoes the selection and cursor. A node inspection reports the action
and count of audited runs by zero-based evidence index. A handoff can
supply the formal next step as reference text. Frontier and blocked
lookups return known reason codes and links. Discard late replies on
navigation, publication change, access loss or workspace replacement.
