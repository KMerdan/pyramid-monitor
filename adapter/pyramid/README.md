# Pyramid Task 5.3.0 reader

Use `pyramid.Bind(ctx, cfg)` after authorizing a local Git worktree. Keep the
reader in that registration and call `reader.Read(ctx, observedAt)` with a
fixed observation clock. Cancel the context when the registration is revoked
and discard replies from an obsolete registration. A changed branch, worktree,
plan generation or installation requires a fresh binding. Context and commit
changes between polls are normal.

Supply all five `Config` fields from trusted settings. `Root` and `Runtime`
are canonical absolute directories. `Python` selects an absolute trusted
Python 3.10+ interpreter. `CheckpointDir` names the same private base used by
Core, including when it does not exist yet. Keep the runtime, interpreter and
checkpoint base outside the watched worktree. `WorktreeID` is an opaque
registration key. The reader does no
discovery, installation, migration, enrollment or caching.

## What a poll means

| Source | Retained information |
| --- | --- |
| `validate` | Format 3, valid publication and full context |
| `inspect --status --full` | Lifecycle, verification mode, availability, closure and focus readiness, recorded gate decisions |
| `inspect --continuation` | Working and paused execution, presence of saved checkpoints and handoffs |
| `inspect --parallel-ready --max-agents 3` | Task IDs in groups, serial tasks and conflict pairs |
| Published event envelopes | [Protocol v1 observations](../../protocol/README.md) in graph order with the event's own context and timestamp |

`Snapshot.Current` describes Core's readiness checks during the poll.
`RecordedGates` and published audit events preserve historical decisions.
Coverage stays `unconfirmed` on this baseline. A saved handoff does not prove
the sources still match. `SourceComparison` stays `unknown` even when a tracked
file changes without a graph update. There is no resume recommendation.

The adapter reads the project manifest and committed head for binding, then
only event schema, ID, timestamp, kind, node and publication identity from the
active event directory. It skips unrecognized kinds and older events without
committed context. It never projects command lines, plans, owner names, guards,
private recovery IDs, source content or raw diagnostics. Generated graphs,
ready lists and report counts supply no verdict. Only `Snapshot.Observations`
uses the wire observation schema. Each event's `current` freshness describes
the publication check, independent of proof or handoff freshness.

## Isolation and limits

The reader uses explicit arguments, a clean environment and `/usr/bin/git`.
Python runs in the selected installation with bytecode writes and usage
recording disabled. A root marker and reciprocal linked-worktree pointers
prevent fallback to a parent checkout. The reader checks the Git identity,
runtime scripts, metadata and per-workspace checkpoint inventory before and
after queries and again after reading events. It compares device, inode, size
and change time and rejects links, multiply linked files and special files in
inventoried trees. A failed poll returns an error and an empty snapshot.
These consistency checks assume a trusted installation and local filesystem.
They cannot make several independent CLI calls an atomic filesystem transaction.

| Limit | Bound |
| --- | --- |
| Native queries | 2 for a closed or archived plan, 4 for active, 5 if a continuation needs rechecking |
| Git reads | 1 at binding, then one per query plus two per poll |
| Deadline | 20 seconds per bind or poll, 6 seconds per process, subject to a shorter caller deadline |
| Process output | 1 MiB each for stdout and stderr |
| Inventory | 20,000 entries, 32 levels, 64 MiB per tree and 8 MiB per file |
| Headers and Git pointers | 64 KiB each |

## Reproduce

Run the standard-library tests on macOS or Linux with Go 1.25+ and Git.
The additional integration suite requires an explicitly selected, trusted
5.3.0 installation with its example assets and an absolute Python path.

```sh
go vet ./...
go test -race ./...
PYRAMID_TEST_RUNTIME=/absolute/path/to/pyramid-task \
PYRAMID_TEST_PYTHON=/absolute/path/to/python3 \
go test -count=1 -race -tags integration -v ./adapter/pyramid
```

The fixture builder alone creates and changes disposable projects. The
adapter trace checks every command, arguments, working directory, query count
and environment. Polls compare inventories before and after. The deterministic
replay expects one failure, one pass and a pause, with the audit currently
blocked and source freshness unknown. Adversarial cases delay a reply across
plan, checkpoint, branch and runtime changes, redirect metadata, and exercise
two linked worktrees with identical event IDs.

With the 5.3.0 example assets, expect 30 native queries and 45 Git reads across
active, archived, restored, working, checkpointed, paused and edited states of
the legacy plan. The candidate-bound plan takes 9 queries and 14 Git reads for
active and blocked states. These totals include binding and exclude fixture
setup and independent CLI comparisons.

### Explaining readiness

Pyramid 5.3.0 includes both locked dependents and explicit holds in
`blocked`. Keep that native count. The display can distinguish a hold
from a waiting dependency using the separate `holds` list. Only its
node references and the native `outcome` reference are projected.
A missing list leaves this distinction unknown. Ignore free-form reasons
and never treat a downstream lock alone as a request to interrupt work.
