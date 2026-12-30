# ![Pyramid Monitor](docs/readme/cover.en.svg)

[日本語](README.md) · [简体中文](README.zh-CN.md) · **English** · [![Go verification](https://github.com/KMerdan/pyramid-monitor/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/KMerdan/pyramid-monitor/actions/workflows/ci.yml) · Go 1.25+ · macOS / Linux · [Apache-2.0](LICENSE)

**Pyramid Monitor tracks development progress, test results and AI usage on your machine.** See what is blocked in each authorized Git worktree or export a week of activity as Markdown.

[Install](#install) · [Offline demo](#run-the-example) · [Architecture](#system-architecture) · [Connect a project](#connect-a-project) · [Read the status](#read-the-status)

| Question | Input |
| --- | --- |
| What is waiting for review? | [Pyramid Task 5.3.0 or 5.4.0 records](adapter/pyramid/) |
| Where did the tokens go? | Authorized [Codex, Claude Code or OpenCode history](adapter/history/). Estimates stay separate from measured usage. |
| What happened last week? | [Recorded activity](engine/weekly/) for a worktree |
| How many CI tests failed? | [JUnit XML](adapter/junit/). Analyze it offline without Task or a running service. |

## Install

Use Git and Go 1.25+ to build the `monitor` CLI and the `monitord` service from source.

```sh
git clone https://github.com/KMerdan/pyramid-monitor.git
cd pyramid-monitor
go mod download
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/monitor ./cmd/monitor
CGO_ENABLED=0 go build -trimpath -o bin/monitord ./cmd/monitord
bin/monitord check
```

Look for `engine self-check passed`. The check exits without starting a service. [Start at login on macOS](packaging/macos/) if you want a persistent setup.

## Run the example

Try [eight synthetic observations](testdata/day.json) from the day daylight saving time starts in New York. No project registration is needed.

```sh
bin/monitor analyze -input testdata/day.json \
  -zone America/New_York -start 2026-03-08 -end 2026-03-09 \
  -as-of 2026-03-08T20:00:00Z
```

Expect `event_count` **4** and `duplicate_count` **1**. Three records fall outside the time window and two copies of the same start event count once. [Compare the full result](testdata/day.expected.json).

## System architecture

![monitord reads selected sources, stores local history and serves the same worktree snapshot to the CLI and Orca sidebar.](docs/readme/architecture.en.svg)

1. **Register.** Bind a directory you authorize to a worktree ID.
2. **Analyze.** `monitord` reads your selected sources and stores activity history in a private, per-user SQLite database.
3. **Read.** The CLI and the [Orca sidebar](https://github.com/KMerdan/pyramid-monitor-orca) share the same worktree snapshot over a local Unix socket. [Pyramid Task](https://github.com/KMerdan/pyramid-task) handles project tests and acceptance.

## Connect a project

**Terminal 1.** Stop any existing `monitord` before registering. Replace all four paths with absolute paths on your machine. Use a Git worktree with `.pyramid/`. Keep the trusted Task runtime, Python interpreter and private checkpoint directory outside the monitored worktrees.

```sh
root="/absolute/path/to/worktree"
PYRAMID_RUNTIME="/absolute/path/to/plugins/pyramid-task"
PYTHON="/absolute/path/to/python3"
PYRAMID_CHECKPOINT_DIR="/absolute/path/to/private/checkpoints"

id="$(bin/monitord register -root "$root" -metadata .pyramid)"
printf '%s\n' "$id"
bin/monitord serve -grant "$id=$root" \
  -runtime "$PYRAMID_RUNTIME" -python "$PYTHON" \
  -checkpoints "$PYRAMID_CHECKPOINT_DIR"
```

Save the printed ID. Leave the service running. In **terminal 2**, open the same `pyramid-monitor` directory and replace `YOUR_REGISTRATION_ID` with that ID.

```sh
id="YOUR_REGISTRATION_ID"
bin/monitor snapshot -worktree "$id"
bin/monitor report -worktree "$id" -as-of "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  -zone Asia/Tokyo -format markdown
bin/monitor watch -worktree "$id"
```

These commands show the snapshot, a weekly report in Tokyo time and subsequent updates. Press Ctrl+C to exit `watch`. Use Ctrl+C in terminal 1 to stop the service. You can reuse the original ID on restart.

## Read the status

| Status | Meaning and next step |
| --- | --- |
| `current` | The latest read succeeded. Individual metrics can still be unknown. |
| `stale` | The last reading retains its original timestamp. Check again after active writes finish. |
| `unavailable` | There is no reading to display. Check permissions and Task state. Re-register a replaced directory. |

**If a write is waiting**, check whether the daemon was suspended while holding a shared lock. After `SIGSTOP`, resume the process with `SIGCONT` before stopping it normally. Leave the lock file intact.

[Service setup and recovery](internal/service/) · [Quality](engine/quality/) · [Usage](engine/usage/) · [Protocol](protocol/) · [Analysis reference and development](REFERENCE.md) · [Measurements](qualification/)
