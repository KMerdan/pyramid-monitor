# Pyramid Monitor on macOS

Monitor runs as your login user. The package contains the `monitor` CLI,
`monitord` daemon and `monitorctl` service manager. No administrator rights,
Orca installation or Pyramid runtime are required to serve registered
history. Live Pyramid reads and Codex counters are separate opt-ins.
All service traffic uses a private Unix socket. No TCP listener is installed.

## Verify and install

Use a trusted build or obtain the archive digest through a trusted release
channel. A checksum downloaded beside an archive detects damage but cannot
establish who published it. These local builds have no Developer ID signature
or notarization. Follow the normal macOS trust process for your environment.

The example uses an Apple Silicon build. Choose `amd64` for Intel.

```sh
name=pyramid-monitor-v0.13.0-darwin-arm64
shasum -a 256 -c "$name.tar.gz.sha256"
tar -xzf "$name.tar.gz"
cd "$name"
shasum -a 256 -c SHA256SUMS
./monitorctl --version
./monitord check
```

Check each result before continuing. Work from a private directory outside
your projects. Registration and installation are separate, explicit actions.
For each approved worktree, register its canonical absolute root while the
daemon is stopped. For Git without Pyramid, omit `-metadata .pyramid`. For a
non-Git root, specify both `-plain` and `-metadata NAME`.

```sh
root=/absolute/path/to/approved/worktree
id=$(./monitord register -root "$root" -metadata .pyramid)
./monitorctl install -grant "$id=$root"
bin="$HOME/Library/Application Support/Pyramid Monitor/current"
"$bin/monitorctl" status
"$bin/monitor" snapshot -worktree "$id"
"$bin/monitor" watch -worktree "$id"
```

Keep each ID and approved root privately. Repeat `-grant ID=ROOT` to serve
additional registrations. Only listed, previously registered roots can be
resumed. A failed first start can leave an installed, stopped configuration.
Repair the grants, use `configure` and then `start`.

### Live sources

With the agent stopped, `configure` replaces the entire allowlist and all
source options. Every listed grant must support the selected sources.

```sh
"$bin/monitorctl" stop
"$bin/monitorctl" configure -grant "$id=$root" \
  -runtime "$PYRAMID_RUNTIME" -python "$PYTHON" -checkpoints "$PYRAMID_CHECKPOINT_DIR"
"$bin/monitorctl" start
```

Choose an installed, trusted Pyramid Task 5.3.0 or 5.4.0 runtime, an absolute Python
executable and its private checkpoint base outside the worktrees. Add
`-receipts` only to authorize usage evidence. To include the current plan's
private model counts and measured Codex worker turns, also pass
`-activity "$PYRAMID_USAGE_DIR"` with an absolute directory outside the
worktrees. By default, Pyramid Task uses `$HOME/.local/state/pyramid-task`
unless `XDG_STATE_HOME` or `PYRAMID_USAGE_DIR` is set. To read counters for an
explicitly approved account, add `-codex-home "$APPROVED_ACCOUNT_HOME"`.
The latter works on its own. Installation and removal never change user
hooks, other jobs, applications or a repository. A missing collector can
leave data stale or unavailable. Every activation needs a first reading of
the first grant. If a Pyramid Task change was cut short in that project, run
its `validate` before `start`, `restart` or `update`. It finishes the change
or names the command that does. Monitor never does this itself.

## Operate the service

| Command after `"$bin/monitorctl"` | Effect |
| --- | --- |
| `status` | Check the launchd job, active version pointer and a v1 snapshot of the first grant. A successful snapshot can still describe stale source data. |
| `diagnose` | Also check binary checksums, versions and rollback compatibility. Output excludes grant IDs, roots, payloads and launchctl environment details. |
| `stop` | Boot out this exact job, wait for its registry lock and remove its login plist. Grants and history remain. |
| `start` | Install the login plist and start the managed version. If already enabled, check its health. |
| `restart` | Stop and reload this job with the same grants. |
| `recover` | Restore the last committed version and enabled state after an interruption. |
| `rollback` | Switch to the previous compatible version using the same private store and settings. |
| `uninstall` | Validate managed releases, stop the job, remove its plist, checksummed files and settings. Keep registration history and all external collectors. |

The job label is `io.github.kmerdan.pyramid-monitor` in the current
`gui/UID` launchd domain. Login starts the enabled agent. With
`-runtime`, the job uses standard macOS scheduling for interactive
requests. A history-only job keeps background
scheduling. Rollback writes the older agent format for compatibility. KeepAlive requests
a restart after a crash, throttled to 15 seconds. On a second start the
exclusive registry lock protects the running service. On restart the daemon
can remove a dead socket owned by this user. Never remove a live socket
or stop jobs by process name. Resolve an unexpected job, file or owner
before retrying. Use `stop` before running the daemon directly.

## Update or roll back

Verify and extract the new archive in a separate folder. Run the **new**
controller from that folder. An already installed version cannot be replaced
with different bytes. Do not overwrite files in `current`.

```sh
./pyramid-monitor-v0.13.1-darwin-arm64/monitorctl update
"$bin/monitorctl" diagnose
"$bin/monitorctl" rollback
```

The controller checks all three binaries before stopping a running agent.
For a start, the target daemon holds the registry lock and rehearses its
migrations on a temporary private copy, including SQLite sidecars. The
controller atomically switches the version link and verifies a live snapshot
before committing the new settings. It waits up to 40 seconds for that
first snapshot. An activation failure attempts to restore
the previous configuration. A stopped service stays stopped during updates.
Its migration rehearsal runs on the next start.

The oldest tested reader for Core test summaries is Monitor `7b9dfbf`.
Earlier readers such as `84ab28a` also speak protocol 1.0 but can count
a supplemental `pyramid.tests` record as an extra event. Before stopping
the job or switching versions, `rollback` verifies the previous package
and runs its `monitor report -input -` against a fixed offline sample.
The reader must report one event, one attempt and the correct pass, fail
and skip counts. This check never opens your history. It applies even
when stopped or when you have collected no test results.

If the check fails, `diagnose` shows `rollback_available=false`. Keep the
current version or update to a compatible package. This check covers the
packaged report reader. It assumes a matching daemon and cannot guarantee
compatibility with future history formats. Manual downgrades and those
performed through an older controller or `update` bypass the rollback
check and are unsupported.

Run `monitorctl recover` from a verified extracted package if interrupted,
including when the installed link is unavailable. If a migration fails, keep
the original databases and sidecars together. Run the candidate's
`monitord preflight -grant "$id=$root"` while stopped to reproduce it on a
copy. Verify grants, available space and schema support. Recover using a
compatible build. Do not downgrade SQLite pragmas, delete a history or
restore an older registry over newer revocations to force startup.

The printed protocol 1.0 is the compatibility baseline. A client offering
1.1 can also receive optional snapshot details from the daemon.
These builds support registry schema 1
and history schemas 1 and 2. The compatible history migration to schema 2
is transactional. Rollback changes binaries only. Check protocol and on-disk
compatibility before a future major upgrade. A pinned v1 watch retries after
a connection loss once it has received a cursor. An unsupported major or a
revoked grant requires separate action.

## Data ownership and deletion

| Owner and location | Retention |
| --- | --- |
| Monitor under `~/Library/Application Support/Pyramid Monitor` | Private settings include grant IDs, roots and selected source paths. Immutable version directories remain available until uninstall. |
| Monitor under `~/Library/LaunchAgents/io.github.kmerdan.pyramid-monitor.plist` | While enabled, private launch arguments include those paths. Other processes of the same user may see arguments. |
| Monitor under `~/.pyramid-monitor` | Private registry, per-grant SQLite histories, WAL sidecars, discovery and socket. The directory uses mode 0700, socket and databases 0600. The socket path is limited to 103 UTF-8 bytes. |
| Core, Orca and optional counters | The original project, account settings, hook files and counter ledgers stay under their respective owners' retention policies. |

The agent sends standard output and error to `/dev/null` and retains no
application log. macOS controls its own launchd and crash diagnostics. Keep
diagnostic output private. Interrupted operations can leave private
`.preflight-*` database copies in the registry, `.stage-*` or `.select-*`
folders under the installation directory, or `.monitor-*` temporary files
there or in LaunchAgents. These copies can include grant IDs and paths.

Uninstall verifies each release manifest before stopping the agent. It
removes verified executables first and each manifest last. If interrupted
during removal, retry `monitorctl uninstall` from a verified extracted
package. Files without a release manifest and unrecognized items stay in
place. A notice reports remaining items under the installation directory.
Inspect retained copies privately while the agent and controller are
stopped. Before reinstalling the same version, move its retained version
directory and contents to a private backup location outside the installation.
Never delete files by prefix alone.

To retire and then permanently delete one history, stop the agent and remove
that grant from its configuration, or uninstall first. Run these separate
commands from a verified extracted package. Revocation alone preserves data.

```sh
./monitord revoke -worktree "$id"
./monitord delete -worktree "$id"
```

Deletion refuses active grants and removes only that revoked database, its
sidecars and registry row. Retain the registry for other worktrees. Once
all grants are removed and the agent is uninstalled, the owner may separately
remove the unused private Monitor directory and private backup copies.
Filesystem backups may retain data.

## Build and verify from source

Use Go 1.25.0 and Python 3.10+ for the archive builder. Populate the pinned
Go module cache before building offline. These commands create local,
deterministic archives and SHA-256 files. They publish nothing.

```sh
export GOTOOLCHAIN=go1.25.0
go mod download
python3 -I -B scripts/package_macos.py v0.13.0 --output "$PWD/bin/releases"
python3 -I -B scripts/package_macos.py v0.13.1 --output "$PWD/bin/releases"
(
  cd bin/releases
  shasum -a 256 -c *.sha256
  for package in *.tar.gz; do tar -xzf "$package"; done
)
MONITOR_TEST_PACKAGES="$PWD/bin/releases" go test -race -count=1 -tags packaging -v ./cmd/monitorctl
sh scripts/verify.sh
```

The macOS harness uses a temporary home, real binaries, a pinned client,
SQLite, `plutil` and a simulated launchd domain. It never loads a login item.
On a separate disposable macOS user, verify actual login startup, duplicate
start, crash relaunch, logout/login, stop across login and uninstall with
Orca closed. Check that unrelated jobs are unchanged and a second login
cannot access the first user's socket.

## License

See `LICENSE` in the extracted archive for the Apache License, Version 2.0.
