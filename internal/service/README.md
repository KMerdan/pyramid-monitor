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

Supply absolute paths to a trusted Pyramid Task 5.3.0 installation, its
interpreter and the private checkpoint base. Keep all three outside served
worktrees. Every grant using this reader requires a Git checkout with pinned
`.pyramid` metadata. Optional settings apply to the full list of grants.

- Add `-receipts` to include supported local Pyramid usage evidence. Counts
  alone cannot identify a persona or phase.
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
