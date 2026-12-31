# Optional Codex counters

This adapter covers local Orca workers and optionally new ordinary Orca chat requests using a managed Codex account on macOS. Normal commands stay unchanged. Neither opening a panel, running Monitor, nor registering a worktree installs a hook. The opt-in Python 3.10+ hook is separate from the Go reader. Use a trusted Python interpreter and inspected code.

## Connect one account

From the intended account in Orca, first inspect the registration. Run these examples at the Monitor repository root.

```sh
python3 -I -B adapter/codex/hook/automatic.py status --shared
```

To opt in to temporary worker counters for this account, run

```sh
python3 -I -B adapter/codex/hook/automatic.py enable --shared
python3 -I -B adapter/codex/hook/automatic.py status --shared
```

To include new ordinary chat requests as well, select one exact working directory. Preview the change with `--dry-run` before applying it. This mode retains temporary worker counters across the account. It adds chat counters only for the selected directory. Selecting a different directory replaces the previous chat scope. The command stores the worktree identity as a digest. It cannot recover earlier usage.

```sh
python3 -I -B adapter/codex/hook/automatic.py enable --shared --include-chats --worktree /absolute/root --dry-run
python3 -I -B adapter/codex/hook/automatic.py enable --shared --include-chats --worktree /absolute/root
python3 -I -B adapter/codex/hook/automatic.py status --shared --worktree /absolute/root
```

Orca can recreate its mirror from `~/.codex/hooks.json`. The shared source and the current account's mirror each receive one `PostModelRequest` command. The command checks the exact account and requires an Orca session before starting Python. Other accounts may see the registration. Locally managed accounts without a shared source can omit `--shared` for all steps.

A registered command has **unknown trust**. Review the pinned observer under `~/.local/state/pyramid-monitor/hooks/<account>` and its interpreter in Codex `/hooks`. Trust only the inspected command. If the event is unavailable or disabled, leave usage unknown.

Check that both status lines report the intended `include-chats` mode and `observer=current`. A status of `legacy-symlink` means Orca mirrored the old observer directory as a link. Upgrading moves the registration to a private observer and leaves the link and its target untouched.

With `--worktree`, status checks whether the chat scope matches, counts candidate files for the exact root and shows the short local session label if available. It reads no counter contents. Compare the count before and after a **new** completed request from that directory. Zero files means there is no delivery evidence yet. Check that the host exposes [PostModelRequest](https://developers.openai.com/codex/hooks), passes a matching `CODEX_HOME` and `ORCA_AGENT_SESSION_ID`, and loads the reviewed registration. A file count alone cannot establish successful import or task attribution.

- Upgrade by inspecting the new code, repeating `enable` with the intended flags, checking both registrations and reviewing trust again when the command changes. Repeating an unchanged enable is a no-op. Run `enable --shared` without `--include-chats` to return to temporary workers only.
- Stop new collection with `python3 -I -B adapter/codex/hook/automatic.py disable --shared`. Check for two absent registrations and remove any obsolete trust entry in Codex. Other hooks and accounts remain intact.
- Files are replaced individually. If interrupted, check both registrations before repeating the action. Original hook configurations are backed up privately alongside the pinned observer. Never publish these backups. Removal retains backups, pinned files and stored evidence. Delete only your own obsolete copies after confirming nothing still references them.

## What is counted

The hook accepts completed sampling diagnostics with matching root session and thread IDs. By default it treats a null `transcript_path` as a temporary worker signal in any working directory. With `--include-chats` it also accepts a nonempty string there for the selected worktree only. The hook relies on this field to distinguish request types. It never opens a transcript or stores its path. Failures, subagent events with a different thread ID, unsupported payloads, missing fields and inconsistent totals are ignored. The payload limit is 64 KiB. A diagnostic failure returns silently.

Counters measure observed requests only. A uniquely matching Pyramid receipt can assign a turn to a task or phase. Ordinary chats without a matching receipt stay unassigned. A missing event cannot be inferred from elapsed time or reconstructed from chat history.

Each immutable request records five integer counters, a millisecond UTC timestamp, a schema name and an opaque origin. File names use SHA-256 digests of turn identity, request identity and counter evidence. Input already includes cached input. Output already includes reasoning. A distinct response, or a new request attempt when the response ID is unavailable, counts separately. Replaying a notification does not add a request.

Storage is local under `~/.local/state/pyramid-monitor/codex/<account>/<cwd>`. Both directory keys hash the canonical path, device and inode. Collection continues while the service is offline. The reader requires explicit authorization for the exact account and checkout. A nested working directory is separate. No ancestor search, path guessing, automatic import of other accounts or attribution to workflow phases occurs here.

The bounded Go reader accepts private flat JSON files up to 4 KiB each. It rejects a scan beyond 16,384 directory entries before importing any rows. Archive verified old data privately before retrying. A conflict within a scan excludes that identity. Preserve the files until the durable destination confirms delivery.

An explicit legacy scope with no account selection reads the old `~/.local/state/pyramid-task/orca-monitor-v1/<path-hash>` ledger in place. It cannot prove the former account or checkout instance. Confirm that ownership separately before importing. Legacy cumulative turn totals are reconciliation evidence and must never be summed with request totals. The wire projection carries only opaque keys, source, timestamps and input/output counts. Session attribution and phase matching are tracked in [M08](https://github.com/KMerdan/pyramid-monitor/issues/8).

The service integration at `internal/ingest.Counters` takes a live worktree registration and the separate account choice. It checks the grant again on each bounded SQLite commit. A replay of the same ledger leaves the published cursor unchanged. Revoking access stops import. Use `disable` separately to stop the offline observer.

## Verify locally

```sh
python3 -B -m unittest discover -s adapter/codex/hook -v
go test -race ./adapter/codex
go test -race -tags hooktest ./internal/ingest
```

All fixture accounts and diagnostics are synthetic. No running Codex, live hook installation or trust grant is needed.
