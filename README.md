# Pyramid Monitor

Pyramid Monitor will explain development progress, quality and resource usage across explicitly registered worktrees. Clients can follow different projects at the same time.

**Status** · Architecture and delivery planning. This repository does not contain an installable daemon yet.

[Delivery board](https://github.com/users/KMerdan/projects/4/views/5) · [Ready work](https://github.com/users/KMerdan/projects/4/views/3) · [Issues](https://github.com/KMerdan/pyramid-monitor/issues)

## Ownership

| Component | Responsibility |
| --- | --- |
| Go engine | Reconcile observations, report freshness and compute workflow, quality, performance and weekly metrics. |
| Local daemon | Give each registered worktree its own queue, durable cursor and storage boundary. Bound total work across all projects. |
| CLI | Query a live service or run the same engine on an offline fixture. |
| Adapters | Read published Pyramid facts, opt-in usage counters, Git and CI results. Keep source-specific formats outside the engine. |

[Pyramid Task](https://github.com/KMerdan/pyramid-task) owns its full workflow, native tools, estimates, evidence and decisions. Monitor cannot launch agents, run project tests or write a task verdict. [The Orca client](https://github.com/KMerdan/pyramid-monitor-orca) consumes versioned responses. The service runs independently of that client.

## First release

Use a per-user process on macOS, SQLite WAL on local storage and JSON-RPC over a local Unix socket. Advertise capabilities, return a scoped snapshot with a cursor, then send change notifications. Recover from missed notifications by rereading the affected source. Source evidence stays authoritative.

The first adapter must work with existing Pyramid 5.3.0 projects. New read APIs may improve efficiency independently. The project also includes a CI-only fixture to test the engine without Pyramid or Orca.

## Verification

Use synthetic fixtures and independently calculated expected results. Report measured, estimated, unmatched and missing usage separately. Include failure and recovery cases, exact commands, candidate revisions, test totals and redacted artifacts. Never commit local observations, project directories, credentials or conversation content.
