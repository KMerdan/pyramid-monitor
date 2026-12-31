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
`ActivityDir` is Core's private usage directory. Only its record of model
requests is watched, not the usage log beside it that changes with every
command. Set `Receipts` if `read` collects the project's model receipts. Leave
unused settings empty. Never derive any of these paths from a client.

- `read(ctx, changes, previous)` computes a candidate. On the first attempt
  `previous` is nil. When `changes.Pyramid()` is true, bind the
  [Pyramid reader](../../adapter/pyramid/) to this grant and read with an
  explicit clock. Rebinding covers branch and plan changes. A meter-only
  update can reuse the previous native result. If neither `Publication` nor
  `Events` changed, pass the previous view to the reader's `Refresh`. It
  reads the current state again and keeps the published history. A source
  edit, a checkpoint and a recorded request then cost no event reads.
- Use `AddWithCommit(reg, inputs, read, commit)` for durable ingestion.
  `commit(ctx, candidate)` runs after the source comparison and grant check,
  outside the queue lock. Use the scoped store transaction, honor cancellation
  and make delivery idempotent across retries or an interrupted shutdown.
  Freeze the value, including nested slices and maps, before returning.
- `binding.Snapshot(ctx)` waits for the first attempt, checks the grant and
  looks into its metadata directory.
  Match the returned `Cursor` against a requested subscription cursor and
  wait on that same snapshot's `Changed` channel. A mismatch requires a new
  snapshot. Channel closure means reread and reattach, including after a
  stale transition. No subscriber list is retained. Dropping the channel
  or cancelling a waiter leaves all other clients and the computation alone.
- On failure return the last accepted value with `Stale`, its original
  `CheckedAt` and the first `StaleSince`. `Recovery` is set as long as the
  source reports a change that was cut short and its owner must finish. It
  gets a new cursor of its own, so clients reread. A busy, locked or denied
  source never sets it. A changed plan ID or creation time retires the
  previous value immediately, even while the new plan itself cannot be read
  and also if the plan is replaced during a read.
  Before any success return `ErrUnavailable`. A retired binding denies access.
  A fresh service always reconciles and issues new opaque cursors, even when a
  grant is resumed.
- A denied source has no last value. A read that fails with `ErrAccess` of the
  store or the reader withdraws it. So does every denial that `Check` or
  `Readable` of this registration met after the value's own read began, no
  matter who asked or how soon access returned. The scheduler adds its own
  denials to `Denials()` of the registration. A late reply from before one is
  discarded. The listener looks for one every 100 ms, closes `Changed` and
  orders a new read. Until that has succeeded `Snapshot` waits for a running
  attempt or returns `ErrUnavailable`. `Withdrawn()` tells a subscriber that
  the value was taken back, so that it need not wait as well. A registration
  that cannot be verified, which is `ErrUnsure`, counts as denied, also if Git
  just does not answer.
- A denial can begin and end while `read` runs. Core and Git then fail without
  a reason or answer without what they could not open. After every read, failed
  or not, the scheduler therefore looks for the trace of one. Taking a
  permission away and giving it back changes the change time of a file or
  directory, but not its identity, links, size and modification time. If that
  happened to anything the read depends on, its result and the last value are
  gone and another complete read follows at once. A commit, a checkpoint,
  another branch and any other write leave more than that and stay ordinary
  changes, and so does whatever happens to a file that no read opens.
- Something that was both denied and written during a read leaves no such
  trace. If `read` fails with `ErrAccess` because Core reported the denial, the
  last value is gone all the same, and another read follows at once since the
  source has changed. With the reader's `ErrUnsure`, which means that Core
  failed over [something that is there](../../adapter/pyramid/README.md#failures-that-name-no-denial)
  and that changed meanwhile, the last value is gone as well. The next read
  follows at once. After three of these in a row Core is asked again after half
  an interval at the earliest, whatever else changes. The regular pass does
  that, so nobody has to write anything for the project to come back.
  Otherwise this is a change like any other. The read does
  not count and the last value is stale. Two immediate retries are allowed.
  With further writes the regular pass or a new revision can retry. That
  goes for `HEAD`, the branch, `packed-refs` and other files that Git needs as
  well, even if they say the same as before. It does not go for a directory of
  the repository or a pack, since those change with every index refresh or
  during a whole fetch.
- A value can have a method `LacksBaseline() bool`. It tells that Core did not
  find the commit that the coverage of changed lines starts from. That is so if
  the repository does not have it, and also if Git could not get to it. Such a
  value is discarded if anything in the repository was written during the read.
  The next read follows without waiting for another change. After three of
  these in a row the last value stays stale, and Core is asked again after half
  an interval at the earliest, unless there is something else to read. An
  `ErrUnsure` counts among the three. A
  directory above the repository can be a home directory that changes all the
  time, so it causes only one more read. If nothing was written, the value is
  published like any other. It is renewed as soon as the objects of the
  repository change.
- `Config.Notice(grant, reason)` explains failed reads in fixed text without
  paths or project content, once per reason and with an empty reason once
  they succeed again. A needed repair, a missing lock file or an unsupported
  runtime is reported at once, everything else after 30 seconds.

## Work and detection bounds

The default pool runs three workers. Each binding occupies one FIFO slot or
one worker. A running binding can request one follow-up at the tail. Each
attempt has a 30-second cooperative deadline. `Stats()` reports current
and peak queue and worker counts.

On startup, on a hint and every five seconds, check the registration, Git
HEAD and commit, installation and configured inputs. Pyramid metadata, events,
plan-scoped checkpoints, the meter and model requests have separate checks.
Meter and history bindings without a native reader skip the source, metadata,
event and checkpoint inventories.

Core publishes resource claims independently of a task change. Replacing
`resource-claims.json`, `local-v1/resources.json` or `local-v1/resources.commit.json`
under `.pyramid` does not invalidate a reading. The reader and the refresh
queue ignore their write temporaries in `local-v1` as well. The parent
directories still have identity and access checks. Other files, including
`local-v1/switch.json`, still count.

In a Git checkout, use `git status` for tracked changes and `git ls-files`
for untracked files under standard ignore rules. Skip untracked dependency,
virtual environment, Python cache and Rust target directories listed in
[`generatedDirs`](../../adapter/pyramid/changes.go). Tracked fixtures still
count. Git can read file contents to resolve status. For repositories with
configured filters, use indexed names to avoid running clean filters.
Leave dirty files inside submodules to their own worktrees.

Include ignored verification inputs of primary tasks when they name a
file, directory or glob with a fixed top-level component. Only an explicit
file can opt back into a skipped generated tree. A pattern like `**/*.py`
uses ordinary Git scope. Compare candidate paths, inode, mode, size and
change time so a second edit to an already dirty file still counts.
Outside Git, use a bounded metadata walk.

An unchanged successful check skips the adapter. Compare again after a read
and discard a result spanning a change. A current result means the last
reading matches these checks. Only Core evaluates verification evidence.
Changes outside this scope or restoring all observed stamps can go undetected.

The parts of the repository that a read [depends on](../../adapter/pyramid/README.md#denied-access)
are compared as well, but only for a lost permission, since normal Git work
changes them all the time. If a runtime measures changed lines, that includes
the directories of its objects and the packs, and around a read each object in
a file of its own. An object that was out of reach for the last read causes
another one as soon as it is back.

The trace of a lost permission has limits. It looks the same if `install -d`
meets a directory that exists, if a tool restores the time of a directory after
it wrote there, if an attribute is added or if a hard link comes and goes.
Where the file system notes that `chmod` set the same mode again, which APFS
does not, that does too. It costs one more read, during which clients get no
value. A file that was both denied and written during a read, or a directory in
which an entry came or went, only counts as changed unless Core reported the
denial or failed over just that place. With a directory or pack of the
repository the read even stands if it does not lack the baseline. [Nothing
else](../../adapter/pyramid/README.md#denied-access) in it comes from there. A
denial that leaves no trace in the file system, such as one by macOS privacy
settings, shows only while it lasts or if Core reports it. A repository that is
never at rest for the time of one read and does not have the commit keeps the
value stale.

| Limit | Bound |
| --- | --- |
| Inventory | 100,000 candidate paths or non-Git entries, 20,000 each for metadata, events and checkpoints, 16,384 for a ledger, depth 64 |
| Hints | 32 file or directory targets per registration, drained every 100 ms using kqueue on macOS or inotify on Linux |
| Listener loss | Every event, overflow or read error requests reconciliation and watch replacement. Missing paths, failed watches, and entries outside the watch budget are covered by the periodic pass. |
| Objects | The first 20,000 files of single objects. The rest is not compared. |
| Processes | A Git source check normally runs three commands for settings, tracked changes and untracked names. Scoped verification inputs can add a fourth. Registration and baseline checks run separately. A stable pass starts no Python. |

## Verify

Run `go test -race -count=1 -v ./internal/refresh` for the six-worktree
trace, including process CPU time excluding children, first-client latency,
read counts and queue bounds. It holds one adapter, floods another with
10,000 hints and expects adapter counts of 1, 2, 1, 1, 1, 1. Other tests
exercise OS-only and timer-only recovery, same-size source edits with
restored mtimes, branch and commit changes, directory replacement,
failed commits, revocation and a deliberately late reply.

Use a trusted Pyramid Task 5.3.0 or 5.4.0 installation for the native replay.

```sh
PYRAMID_TEST_RUNTIME=/absolute/path/to/pyramid-task \
PYRAMID_TEST_PYTHON=/absolute/path/to/python3 \
go test -race -count=1 -tags integration -v ./adapter/pyramid ./internal/refresh
```

The replay uses only disposable projects. Expect five scheduled native reads
for creation, taking a task, saving its checkpoint, restarting and editing a
gated source without a graph publication. Repeated hints and a meter-only
update add zero native reads. Compare with a separate read at the same clock.
