# Six-worktree qualification

**Monitor met the [frozen limits](BUDGETS.md) in this run. Its steady
P95 was 2.283 seconds, about twice the prototype's 1.089 seconds.**
Monitor used 25% fewer Python processes and 22% less total CPU time.
It used more idle CPU, descriptors and local storage. Idle CPU including
children exceeded 3%. The frozen 3% limit applies to the host process.

The budget commit was `7a143f1`. The [redacted trace](measurements.json)
records the measured commit `4859151`, script digests and environment.
This was one complete comparison on 2026-12-27, on AC power, on a shared
Mac16,6 with 16 logical CPUs and 64 GiB RAM. Versions were macOS 27.2.1
arm64, Go 1.27.5, Git 2.54.0, Python 3.15.3, Pyramid Task 5.3.0 and
Node 23.11.1. Small fixture and fault checks preceded the complete run.

## Committed source to client

| Time in ms | Prior worker | Monitor | Change | Monitor limit |
| --- | ---: | ---: | ---: | ---: |
| Cold P50 | 861.655 | 1,345.541 | +56.16% | 3,000 |
| Cold P95 | 1,453.815 | 2,307.883 | +58.75% | 4,000 |
| Steady P50 | 1,001.132 | 1,295.812 | +29.43% | 2,000 |
| Steady P95 | 1,088.551 | 2,283.307 | +109.76% | 4,000 |

Four new processes per observer each read six registered worktrees. The
fourth launch warmed four subsequent waves of six simultaneous commits.
The prototype ran first. Enrollment, builds and fixture setup were outside
the clocks. OS caches remained warm. Eight clients read six worktrees,
three on the first and one on each other. Each series contains 24 project
samples and 32 individual reader times. Use the last correct reader per
project, then sort and take ranks 12 and 23 for P50 and P95. No samples
were trimmed. The sample size supports a local comparison only.

Cold timing begins before spawning the observer. Steady timing begins
just before the last observation of the old head inode, bracketing atomic
replacement from the conservative side. The widest brackets were 2.635 ms
for the prototype and 2.615 ms for Monitor. Timing includes invalidation,
native reads, analysis, delivery and decoding. A correct result must be
current, scoped to the expected worktree and show the new blocked count.
Monitor must also change its cursor and agree across all three readers.
All 32 steady Monitor notifications arrived. The client did no polling.

The prior TypeScript worker ran unmodified under Node, with one module
instance per workspace, synthetic Orca host APIs, saved trust and a
line-oriented panel bridge. Monitor used the production registry, live
collector, SQLite history, analysis and Unix socket service inside a
dedicated build-tagged Go test process. The driver used eight real v1
sessions. Neither arm included a desktop renderer. The prior reader
parallelizes several queries. Monitor runs three refreshes at a time and
persists scoped history. The trace shows two groups of Monitor arrival
times. This comparison does not isolate the cost of any single difference.

## CPU, memory and retention

| Measure | Prior worker | Monitor |
| --- | ---: | ---: |
| Python launches across the matched runs | 320 | 240 |
| Total process-tree CPU time, ms | 64,962.054 | 50,625.138 |
| Host CPU during four steady waves, ms | 527.203 | 1,629.722 |
| Idle observation period, ms | 11,157.924 | 11,078.399 |
| Idle host CPU, % of one logical CPU | 0.700 | 1.249 |
| Idle process-tree CPU, % of one logical CPU | unavailable | 3.986 |
| Idle Python launches | 0 | 0 |
| Peak sampled idle host RSS, bytes | 159,006,720 | 28,868,608 |
| Peak sampled idle runtime heap, bytes | 21,851,288 | 4,334,808 |
| Peak sampled idle file descriptors | 12 | 227 |
| Peak sampled idle goroutines | inapplicable | 49 |
| Private files with the observer running, bytes | 853 | 855,454 |
| Private files after graceful shutdown, bytes | 853 | 217,113 |

Each matched generation needed one validation and four inspections per
Monitor worktree, including a second continuation check. The prototype
repeated them for all three readers on the first tree. The launcher logs
the synthetic tree number and operation, then executes the same trusted
interpreter. Publisher and independent verification calls are excluded.

The four `process_tree_cpu_ms` entries in each cold series come from
`wait4` for each observer and its waited-for children. The fourth includes
steady waves, idle time and a final Monitor history check. Host CPU is
process user plus system time. Twelve idle samples about a second apart
measure host CPU and RSS with all eight subscriptions active. Child CPU
for Monitor added 303.201 ms of routine checks over 11.078 s. The Node
host exposes only its own cumulative CPU during the idle interval.
Instrumenting the hosts adds some work. Heap samples depend on runtime
and collection timing. RSS excludes children. The prototype persisted
only trust tokens. Monitor also retained grants and observation history.
The 227 descriptors leave 29 below the limit, with macOS vnode watches
accounting for up to 32 targets per binding.

## Interruption, load and recovery

The example has three locked dependents and one working claim. Blocking
that claim raises the count to four. Clear and block alternate. Each
native publication adds one event. Independent full CLI inspections and
comparisons of all sorted source and SQLite event IDs confirmed the
expected progression. IDs, paths, event content and cursors stay out of
the trace.

| Stage | Expected and observed versions in worktree order | Blocked counts |
| --- | --- | --- |
| Entry | 2, 3, 2, 3, 2, 3 | 3, 4, 3, 4, 3, 4 |
| Four waves | 6, 7, 6, 7, 6, 7 | 3, 4, 3, 4, 3, 4 |
| Burst | 19, 8, 7, 8, 7, 8 | 4, 3, 4, 3, 4, 3 |
| Final | 19, 9, 8, 8, 7, 8 | 4, 4, 3, 3, 4, 3 |

- Replaying the first tree's last event added zero and counted one
  duplicate. Its history stayed at six. All 59 final events were present
  exactly once. No response crossed a worktree boundary.
- The first tree received 4,160 file writes and 13 graph publications.
  Three intermediate client readings were excluded from final-state
  detection. All three readers caught up in 1,336.666 ms from the final
  commit. The sixth tree's validation slept 2.5 s and delivered in
  3,684.045 ms. The four unaffected trees took at most 2,170.212 ms.
- Four first-tree writers used 512-byte requested socket buffers. The
  stopped subscriber left four bytes of an undrained frame visible.
  A separate 64-request flood disconnected. The scheduler peaked at
  three workers and four queued projects. The actual request and change
  channel capacities were eight and one. These are capacity checks,
  independent of the scheduler's measured high-water marks.
- SIGKILL terminated the observer with all normal clients attached.
  One publication occurred offline. Relaunch started 13.895 ms after the
  commit and all eight new connections caught up in 2,097.079 ms from
  relaunch. OS hints were disabled for that process. A further publication
  on the third tree recovered in 3,878.152 ms through the five-second
  reconciliation timer. No other stable publication was missed at the
  client. Individual kernel events were not counted. Retained state after
  recovery was 249,881 bytes.

## Cache-only IPC

After a separate warm-up on one established local session, 24 snapshot
requests with unchanged sources took 32.267 ms P50 and 34.566 ms P95
against a 250 ms P95 limit. These requests launched zero Python processes.
The measurements include scope revalidation. The prior worker has no
equivalent shared snapshot endpoint.

## Integrated client and service check

A second recorded [comparison](integrated.json) uses commit `5d88dc1`,
including weekly reporting, service packaging and optional v1.1 details.
It uses the same workload and frozen limits, Go 1.25.0, Python 3.12.13 and
Node 22.23.2. Compare observers within a run. Local load and toolchains
vary between runs. The benchmark client uses the v1 baseline.

| Time in ms | Prior worker | Monitor |
| --- | ---: | ---: |
| Cold P50 / P95 | 585.889 / 929.806 | 905.263 / 1,418.700 |
| Steady P50 / P95 | 702.653 / 734.307 | 824.235 / 1,217.569 |

No frozen limit was missed. Monitor was 66% slower at steady P95.
Its idle host used 1.69% of one core, rising to 4.82% with descendants.
The prototype host used 0.04%. Monitor used 227 descriptors and the
prototype used 12. The process trees consumed 28.64 and 31.42 CPU seconds
respectively. Cache P95 was 26.366 ms. A lost hint took 4,035.531 ms
to reconcile. Pinned CLI and sidebar interoperability are separate tests.

## Reproduce

From the repository root, choose a trusted, inspected 5.3.0 installation
and the prior `integrations/orca` source directory. Use a Node release
supporting direct TypeScript imports. The prior code is used only here.
The driver creates short-lived private homes and local Git worktrees.
It never visits a real account, installs a hook or needs Orca running.

```sh
python3 -B qualification/run.py --runtime "$PYRAMID_TEST_RUNTIME" \
  --prototype "$PRIOR_ORCA_SOURCE" --output /tmp/pm14-new.json
python3 -B qualification/score.py /tmp/pm14-new.json
python3 -B qualification/score.py qualification/measurements.json
python3 -B qualification/score.py qualification/integrated.json
python3 -B -m unittest discover -s qualification -v
```

Use a new output path for each run. Scoring exits nonzero on any missed
budget. In the trace, `python` holds validation and inspection counts per
worktree. Client order is the first tree three times followed by the other
five. Durations use a monotonic clock. The fault arm follows the matched
interval and contributes to neither comparison series.

The full run and score both exited 0. All three scoring tests passed.
`sh scripts/verify.sh` and `go vet -tags qualification ./...` passed.
`go test -count=1 ./...` and its `-race` variant each passed 211 tests.
With the selected runtime and interpreter, `go test -count=1 -race -tags
integration,hooktest ./...` passed 217. All had zero failures and skips.
The tagged fixture also cross-compiled for Linux amd64. The measured
workload ran on macOS only.
