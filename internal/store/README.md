# Local worktree registry and observation store

The service owner calls `Open(ctx, dir)` with an existing, dedicated local
directory owned by the current user (mode 0700). Choose it outside every
source project. The store rejects Git checkout ancestors, overlapping project
and state directories, a replaced state directory, and redirected database
files. It never locates a home directory, imports an inventory, edits a project
or starts a collector. One service owns the directory lock until `Close`.

## Grant and check access

1. On explicit user approval call `Register(ctx, Project{Root: absolutePath,
   Metadata: adapterDirectory})`. Set `Metadata` to the adapter's direct child
   directory when one exists. Git projects without such metadata can omit it.
   Outside Git, set `Plain: true` and supply a metadata directory. An invalid
   Git checkout never falls back to plain mode.
2. Retain the returned opaque `ID()` and canonical `Root()` in local service
   state. After restart use `Resume(ctx, id, root)` only for an independently
   authorized root. Authenticate the caller in the service. Never use
   `Register` as a fallback for a failed lookup. Keep local paths and storage
   diagnostics out of RPC messages.
3. Call `Check(ctx)` before source I/O, bind the adapter to the returned root,
   and stop collection on `Done()`. The adapter validates its own descendants
   and source revision. The store checks the binding again for reads,
   subscriptions, and before and during commit. Call `Readable(ctx)` instead
   before showing anything from the metadata directory. It also lists and
   enters that directory and those directly in it, opens no file and looks no
   deeper. `Denials()` grows whenever either gives `ErrAccess` or `ErrUnsure`
   and when a reader that met a denial deeper in the project calls `Deny()`.
   Discard what was read before the latest one, even a reply that is about to
   be sent.
4. Call `Revoke(ctx, id)` to disable the grant durably and retire collectors
   and subscription handles. `Close` ends all live handles while preserving
   grants for restart. Re-enrollment after revocation creates a fresh ID.

### Identity decisions

These synthetic cases cover the relevant
[Core identity contract](https://github.com/KMerdan/pyramid-task/issues/59).
A Core policy or inventory observation cannot authorize Monitor access.

| Observation | Monitor decision |
| --- | --- |
| Same canonical root and directory identities, branch or HEAD changes | Reuse the explicitly approved ID. |
| Linked worktrees with identical commit, plan, task and event IDs | Separate grants. Validate Git's common directory, worktree admin directory and reciprocal worktree pointer. |
| Verified move of a linked worktree | Require a new approval even if Core preserves its policy. Retire the observed prior grant. |
| Clone or byte copy, including a non-Git project | Deny use of the old ID. Allow independent registration of a valid new root. Reject copied Git pointers that still refer back to the original. |
| Path A → B → A or restored metadata | A detected replacement retires the prior grant permanently. Each new enrollment starts with empty history. |
| Missing or redirected root, `.git`, worktree record or metadata, or a worktree pointer that names another place | Deny access and retire the grant. Never select a parent checkout or a cached inventory candidate. |
| Root, Git record or metadata that this user may not inspect at the moment | Deny access with `ErrAccess` and keep the grant, unless the part that can be inspected already shows a replacement. The next check compares the full identity again. |
| The registered directories, but Git does not confirm them. `HEAD` or `config` is missing or damaged, only a repository around this one would answer, or a permission was missing for a moment. | Deny access with `ErrUnsure` and keep the grant. Git has the same words for a repository that is gone, damaged or out of reach, so those alone never retire one. |
| No descriptor or process left for the check, a disk error, or a system Git that does not start, such as after losing the macOS command line tools, or does not answer within two seconds | Deny access with `ErrUnsure` and keep the grant in the same way. |

Only the directories and link files themselves can end a grant. The store reads
them directly and asks Git just once per check for its agreement. It keeps the
error of the call that failed. Another look at a path can come after the
permission returned, and then it proves nothing.

A check that has begun runs to its end even if its caller leaves, because what
it meets concerns every other client. A caller that ran out of time gets the
error of its own context. That alone is no denial.

Identity checks use the canonical path and device, inode and creation time of
each relevant directory. They require macOS or Linux with directory birth
times and, for Git, a system Git supporting `rev-parse --path-format=absolute`
at `/usr/bin/git`. Unsupported layouts such as arbitrary separate Git
directories fail closed. These are point-in-time checks. A move and reversal
between checks that restores every physical identity is unobservable. The
state directory and its parents must remain under trusted local control.

## Publish and read

Each grant owns a separate SQLite WAL file. A mutex and one SQLite connection
serialize its writes and publications. A locked file has a 100 ms SQLite busy
timeout. Each write transaction has a two-second context deadline. A different
grant has its own lock, writer and history.

- Use `Position(ctx, source)` for the last committed adapter position, initially
  empty. Submit a `Batch` with this `After`, a new opaque `Next` and at most
  128 observations totaling at most 1 MiB. Source and position keys follow
  the v1 key syntax. Retrying the identical last batch returns `Replayed`.
  A stale or conflicting position returns `ErrCursor`. Reread the position.
- Supply [v1 observations](../../protocol/v1/observation.schema.json) as
  individual JSON objects. Use decimal integer literals for counters and
  revisions, with revisions fitting unsigned 64-bit storage. Unknown fields,
  duplicate keys, invalid values and mismatched scopes are rejected per row.
  Sources are independent. Give a genuine retry a new occurrence ID. Changes only to
  `observed_at`, `freshness` or equivalent instant formatting are duplicates.
  Immutable conflicts preserve the first accepted evidence.
- One transaction stores accepted history, event and rejection totals, a
  new publication cursor and the source position with its last batch digest.
  Rejected bodies never enter history. Invalid and conflicting rows advance
  the source position with their batch and contribute separate counts.
- `Snapshot` returns the committed totals and opaque publication cursor.
  `History` reads up to 128 accepted records after a local sequence number,
  starting at zero. `Subscribe(ctx, cursor)` attaches under the same lock as
  commit. On `ErrCursor` take another snapshot. A single pending `Changed`
  hint covers all later updates. Read a fresh snapshot on each hint. A closed
  channel retires the handle. Call the subscription's `Close` on disconnect.

## Recovery and deletion

The private registry uses SQLite application and schema identifiers. Each
history also records its binding. Opening a v1 history adds zero-valued
invalid and conflict counters in one transaction, preserving its events,
positions and cursor. Unknown versions, swapped bindings and missing data
files fail closed. Preserve the affected files for recovery. Never overwrite
them or replace a failed resume with enrollment.

SQLite runs with WAL and full synchronization. After interruption, reopen the
store and resume the grant. Reread the source position before retrying. Leave
the database and its WAL together. A failed write publishes no hint.

A detected replacement or explicit revocation first records a private
`.retired` marker for that ID. A busy registry leaves the marker in place
across restart. Further requests deny the old grant and retry the registry
update. Preserve the marker until the store removes it after a durable
denial. An unrelated root supplied to `Resume` cannot revoke a healthy
grant. The store checks the original root for a move or replacement.

Records and the latest receipt per source are retained until explicit deletion,
including after revocation. `Delete(ctx, id)` accepts only a revoked grant,
removes its database and sidecars, then removes the catalog row. Retry after
interrupted deletion. Filesystem snapshots and backups have separate retention.
Deletion gives no guarantee of forensic erasure.

## Verify

From the module root run `go test -race -count=1 -v ./internal/store`. The
tests use disposable local roots and synthetic v1 examples. They interrupt a
child process at the position write after WAL pages spill, reopen, retry and
replay. They also hold an independent SQLite write lock, confirm progress in
a healthy project, revoke, restart and delete the locked project's data.
