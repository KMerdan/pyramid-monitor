# Shared refresh queue

Create one `refresh.New[T](refresh.Config{})` for the user service that owns
the [store lock](../store/). Call `Add(reg, inputs, read)` once per explicitly
authorized registration. Keep the returned binding in the service, independent
of any connected client. On revocation the binding cancels automatically.
`binding.Close()` stops one collector. `scheduler.Close()` cancels all work,
releases watches and waits for workers. Both callbacks must honor their context.

## Collect and publish

Use trusted settings for `Inputs`. Set `Runtime` and `Python` together. Supply
Core's private checkpoint base as `CheckpointDir`. Supply only the selected
account and checkout's already authorized ledger directory as `MeterDir`.
Leave unused settings empty. Never derive any of these paths from a client.

- `read(ctx, changes, previous)` computes a candidate. On the first attempt
  `previous` is nil. When `changes.Pyramid()` is true, bind the
  [Pyramid reader](../../adapter/pyramid/) to this grant and read with an
  explicit clock. Rebinding covers branch and plan changes. A meter-only
  update can reuse the previous native result.
- Use `AddWithCommit(reg, inputs, read, commit)` for durable ingestion.
  `commit(ctx, candidate)` runs after the source comparison and grant check,
  outside the queue lock. Use the scoped store transaction, honor cancellation
  and make delivery idempotent across retries or an interrupted shutdown.
  Freeze the value, including nested slices and maps, before returning.
- `binding.Snapshot(ctx)` waits for the first attempt and checks the grant.
  Match the returned `Cursor` against a requested subscription cursor and
  wait on that same snapshot's `Changed` channel. A mismatch requires a new
  snapshot. Channel closure means reread and reattach, including after a
  stale transition. No subscriber list is retained. Dropping the channel
  or cancelling a waiter leaves all other clients and the computation alone.
- On failure return the last accepted value with `Stale`, its original
  `CheckedAt` and the first `StaleSince`. A changed plan ID or creation time
  retires the previous value immediately. Before any success return
  `ErrUnavailable`. A retired binding denies access. A fresh service always
  reconciles and issues new opaque cursors, even when a grant is resumed.

## Work and detection bounds

The default pool runs three workers. Each binding occupies one FIFO slot or
one worker. A running binding can request one follow-up at the tail. Each
attempt has a 30-second cooperative deadline. `Stats()` reports current
and peak queue and worker counts.

Every five seconds, on startup and on a hint, check the registration, Git
HEAD and commit, optional installation, source tree, Pyramid metadata and
events, plan-scoped checkpoints and optional meter. Compare names and file
metadata including inode and change time. The traversal reads no source
bodies and skips the top-level Git object store. An unchanged successful
stamp skips the adapter. Compare again after a read to discard a candidate
spanning a change. These are point-in-time checks on a trusted local
filesystem. A change that restores all observed stamps is undetectable.

| Limit | Bound |
| --- | --- |
| Tree inventory | 100,000 source entries, 20,000 each for metadata, events and checkpoints, 16,384 for a ledger, depth 64 |
| Hints | 32 file or directory targets per registration, drained every 100 ms using kqueue on macOS or inotify on Linux |
| Listener loss | Every event, overflow or read error requests reconciliation and watch replacement. Missing paths, failed watches, and entries outside the watch budget are covered by the periodic pass. |

## Verify

Run `go test -race -count=1 -v ./internal/refresh` for the six-worktree
trace, including process CPU time excluding children, first-client latency,
read counts and queue bounds. It holds one adapter, floods another with
10,000 hints and expects adapter counts of 1, 2, 1, 1, 1, 1. Other tests
exercise OS-only and timer-only recovery, same-size source edits with
restored mtimes, branch and commit changes, directory replacement,
failed commits, revocation and a deliberately late reply.

Use a trusted Pyramid Task 5.3.0 installation for the native replay.

```sh
PYRAMID_TEST_RUNTIME=/absolute/path/to/pyramid-task \
PYRAMID_TEST_PYTHON=/absolute/path/to/python3 \
go test -race -count=1 -tags integration -v ./adapter/pyramid ./internal/refresh
```

The replay uses only disposable projects. Expect five scheduled native reads
for creation, taking a task, saving its checkpoint, restarting and editing a
gated source without a graph publication. Repeated hints and a meter-only
update add zero native reads. Compare with a separate read at the same clock.
