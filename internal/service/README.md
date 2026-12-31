# Per-user Monitor service

Use the binaries built in the [repository guide](../../README.md). Registration
is an explicit local action. For a Git worktree, give its absolute checkout
root and, when present, the adapter's direct metadata directory.

```sh
root=/absolute/path/to/approved/worktree
id=$(bin/monitord register -root "$root" -metadata .pyramid)
printf '%s\n' "$id"
bin/monitord serve -grant "$id=$root"
```

Omit `-metadata` for Git without adapter metadata. Outside Git, use both
`-plain` and `-metadata NAME`. Keep the ID and root for later starts. Pass a
separate `-grant ID=ABSOLUTE_ROOT` for each registration to serve. Startup
resumes only those explicit bindings. A changed checkout requires a new
approval. Neither a saved ID alone nor a discovery entry can enroll a root.

### Select sources

With no source options, the service reads previously committed history.
To refresh live, use the same registered ID and root in this command
instead of the history-only `serve` invocation above.

```sh
bin/monitord serve -grant "$id=$root" \
  -runtime "$PYRAMID_RUNTIME" -python "$PYTHON" -checkpoints "$PYRAMID_CHECKPOINT_DIR"
```

Supply absolute paths to a trusted Pyramid Task 5.3.0 or 5.4.0 installation, its
interpreter and the private checkpoint base. Keep all three outside served
worktrees. Every grant using this reader requires a Git checkout with pinned
`.pyramid` metadata. Optional settings apply to the full list of grants.

- Add `-receipts` to include supported local Pyramid usage evidence. Counts
  alone cannot identify a persona or phase.
- Add `-activity DIR` to count the model requests that Pyramid Task recorded
  for the registered plan. `DIR` is its private usage directory and covers all
  projects of this user. Pyramid Task itself reads it without a write and
  returns totals only, no request, cost or session. Without this option or
  with a runtime that has no such report the counts stay unavailable. The
  macOS service manager does not accept this option yet.
- Supply [explicit local history paths](../../adapter/history/) to include
  ordinary Codex, Claude Code or OpenCode activity in snapshots and reports.
  These inputs also work without the runtime or request hook.
- Add `-codex-home "$APPROVED_ACCOUNT_HOME"` to scan per-checkout counters
  for one [explicitly selected account](../../adapter/codex/). This option
  also works alone. It never installs a hook or searches for accounts.
  A missing ledger leaves measured usage unavailable.
- The [collector](../live/) combines one [shared refresh](../refresh/) with
  [quality](../../engine/quality/) and [usage](../../engine/usage/) analysis.
  Current reads use authorized sources. Only accepted v1 observations enter
  durable history. Receipt joins and private counter subsets stay local.
  A failed refresh marks a previous reading stale and hides current proof.
  Replacing the plan invalidates its previous reading.
- Both live and history-only sources support [weekly reports](../../engine/weekly/).
  A report pins the store cursor and reads the existing publication. A
  concurrent update invalidates that reading.

### When a grant cannot be read

A read never repairs, unlocks or creates anything in a project. The client
gets `unavailable` until the first successful read. An ordinary refresh failure
leaves a valid prior reading `stale` at its original time. If a required
handoff or head event disappears during a snapshot and Core returns
`retry/unavailable`, the service withdraws the prior reading. Restore the
missing file in Core. The same grant stays unavailable until a complete
read succeeds. The daemon logs the reason without a path.
[Unfinished changes](../../adapter/pyramid/README.md#unfinished-changes)
explains the commands. Run them with the project's own Pyramid Task.

```text
monitord: grant 1f0c2a9e: interrupted Pyramid change, run Pyramid Task validate to finish the model change
monitord: grant 1f0c2a9e: readable again
```

Without permission to read what a reading depends on, for example before macOS
allows access to the folder, every snapshot, report and new subscription gets
`unavailable` as well. No earlier reading and no flag is shown then, whatever
else is wrong with the project, and existing subscriptions end. The grant
stays. Once access returns, the same ID works again with the first complete
new reading. A missing, moved or replaced root ends the grant instead. A
damaged Git repository is like a denied one, and so is a Git that does not
answer in time. Once that is repaired the same ID goes on.

| No access to | Noticed |
| --- | --- |
| The checkout, its repository or a directory above them, the parts of `.git` that identify it, `.pyramid` or a directory directly in it | With the next request, without one within about five seconds |
| A deeper metadata directory, a visible change to source directory permissions or this plan's checkpoints | On the next pass. A timer checks every five seconds while idle. |
| A file that a read opens | On a hint or the next full pass. For checkouts over 100,000 entries, the [idle source scan](../refresh/#work-and-detection-bounds) can wait up to two minutes plus one timer interval. |
| Any of these only for a moment while a read runs | At the end of that read. Its result is discarded, whatever it was, and another read follows at once. |

Between large source scans, the timer checks leaf directory attributes.
A system policy that still permits that check but denies listing a directory
without changing its attributes can take until the next full scan to detect.

The [reader](../../adapter/pyramid/README.md#denied-access) lists what a read
depends on. Losing the runtime or the ledger of `-codex-home` leaves the last
reading `stale`. Losing the directory of `-activity` only affects its counts.

The service does not start while the checkout or `.git` of one of its grants is
out of reach. The grants stay then as well. Start it again once access is back.
The macOS agent does so by itself.

An interrupted change also sets the optional flag
[`core.recovery_required`](../../protocol/README.md#request-flow) on the stale
reading. The [macOS agent](../../packaging/macos/) discards standard error. For
a grant that it has never read, run Pyramid Task `validate` or stop the agent
and start the same `serve` command in a terminal.

### Read a snapshot

In another terminal set `id` to the printed ID. The CLI needs no desktop
application. Each result occupies one line of JSON.

```sh
bin/monitor snapshot -worktree "$id"
bin/monitor report -worktree "$id" -as-of 2026-03-09T05:00:00Z -zone America/New_York -format both
bin/monitor watch -worktree "$id"
```

With only the history source, `events` counts unique accepted observations.
An empty history has a known zero. Source freshness remains unknown. A
`monitor.report` request computes interval activity through an inclusive UTC
cutoff. Current status requires a native publication at or before that
cutoff. The service never infers task status from event totals.

Closing the sidebar ends its watch and leaves the daemon running. Avoid
suspending the daemon while it holds a project's shared lock. Core writers
can wait indefinitely if the process is stopped with SIGSTOP or Ctrl-Z.
Resume it with SIGCONT or `fg` first. Keep `.pyramid/lock` in place.

Stop the foreground daemon with SIGINT or SIGTERM. This preserves the
registrations for a later explicit resume. With the daemon stopped, retire an
individual grant using `bin/monitord revoke -worktree "$id"`. To enable live
revocation of **all** served grants, add `-revoke-on-hup` when starting the
daemon. Sending that process SIGHUP then disconnects all bound clients,
clears the routes and permanently revokes those IDs. The listener stays up
until stopped. New registrations require a restart of this command. Neither
revocation path erases history.

## Storage and access

`~/.pyramid-monitor` must be a real, private directory (0700) outside
checkouts. Keep its parents under trusted local control. Use an absolute,
canonical home path. The socket address may be at most 103 UTF-8 bytes.
Only one daemon can hold the [registry](../store/) lock.

The daemon listens only on `monitord.sock` (0600). It verifies the kernel
peer UID on connection and before scoped delivery, using LOCAL_PEERCRED
on macOS and SO_PEERCRED on Linux. All processes of that user share the
set of explicitly served grants. Each connection pins one grant and can
hold one watch. Open a separate connection to change scopes. No network
listener, remote command, project path or registration method exists in
the [v1 RPC](../../protocol/) interface.

The service atomically replaces `orca-v1.json` (0600) with a version 1
object and one route per served registration. A route contains the canonical
root, directory device and inode as decimal strings and the opaque ID. The
service checks the live allowlist, store grant, current physical checkout
and original session binding on reads, replay and delivery. If a route
file differs from the one published by this process, reads fail closed
even if the swapped ID belongs to a second active grant. Restart the
daemon with independently verified grants to republish the routes.

## Integration and limits

1. Call `Prepare(home)` and open the returned directory with `store.Open`.
   Retain the lock for the service lifetime. Obtain each registration via
   explicit approval or verified resume.
2. Construct `New(home, registry, source)`, call `Register(ctx, reg)` for
   each approved registration and run `Serve(ctx)`. Additional grants may
   be registered while serving. Use `Revoke(ctx, id)` to stop live delivery
   and persist the denial. Registration loss observed by another store
   caller also closes its client sessions and removes the route.
3. Return one immutable `Snapshot` with the matching cursor and UTC
   observation time. Implement `Source.Subscribe` with an atomic cursor
   comparison and attachment to later publications. Return `store.ErrCursor`
   for an expired cursor. Closing the change channel signals a reset.
   Support `Reporter` only when the source can honor the window and cutoff.
4. Limit each subscription to a single pending change hint. The server
   serializes writes from one dispatch loop per client and sends the
   subscription acknowledgement before any hint. It admits 64 clients,
   queues at most eight requests per client, and bounds setup, requests
   and frame writes at four seconds each. Queue overflow or a blocked write
   disconnects that client. A client with a delivered cursor can reconnect,
   renegotiate and resume or take a new snapshot after expiry.
5. Cancel the server context and wait for `Serve` before closing the source
   and store. Shutdown interrupts idle sockets, waits for subscription
   cleanup and publishes an empty route array.

Run `go test -race -count=1 -v ./internal/service ./cmd/...`. Tests use
temporary private homes and actual Unix sockets. They replay the checked-in
[transcript](../../protocol/v1/examples/orca.jsonl), exercise denied routes,
checkout replacement, changes between snapshot and subscribe, cancellation,
reconnection and six simultaneous readers, and log descriptor counts.
