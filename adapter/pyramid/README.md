# Pyramid Task 5.3.0 and 5.4.0 reader

Use `pyramid.Bind(ctx, cfg)` after authorizing a local Git worktree. Keep the
reader in that registration and call `reader.Read(ctx, observedAt)` with a
fixed observation clock. Cancel the context when the registration is revoked
and discard replies from an obsolete registration. A changed branch, worktree,
plan generation or installation requires a fresh binding. Context and commit
changes between polls are normal.

Supply every `Config` value from trusted settings. `Root` and `Runtime`
are canonical absolute directories. `Python` selects an absolute trusted
Python 3.10+ interpreter. `CheckpointDir` names the same private base used by
Core, including when it does not exist yet. `ActivityDir` is optional and
names Core's private usage directory. Keep all of them outside the watched
worktree. `WorktreeID` is an opaque registration key. The reader does no
discovery, installation, migration, enrollment, repair or caching of project
data.

## Supported releases

The installation must name release 5.3.0 or 5.4.0. The number alone enables
nothing, since development builds keep the previous one. The first bind of an
installation reads the usage text of `inspect` and `models`, which opens no
project, and requires every option of the separate queries in the table below.
The answer is kept in memory for exactly those scripts and that interpreter.
Any other release fails with `ErrRuntime`. Run the integration suite against a
new release before adding it to `releases`.

The usage text also decides how to read. A build whose `inspect` offers
`--snapshot` gets that one query, see [below](#one-snapshot-per-poll). Neither
5.3.0 nor 5.4.0 offers it as released. Development builds with either number
can.

The project needs a committed publication, that is `pyramid.json`, `head.json`
and events that carry their context. A project created by Pyramid Task 3.0 to
3.2 has no `head.json` and is refused, as before. The next ordinary change by
a supported release adds the file, which is enough for a project from 3.2 but
not for one from 3.0 or 3.1. A client gets `unavailable`, never an empty
project. Pyramid Crew can still preview such a project because it asks for
less. Do not create the file or change a project only to have it monitored.

## What a poll means

| Source | Retained information |
| --- | --- |
| `validate` | Format 3, valid publication and full context |
| `inspect --status --full` | Lifecycle, verification mode, availability, closure and focus readiness, recorded gate decisions |
| `inspect --continuation` | Working and paused execution, presence of saved checkpoints and handoffs |
| `inspect --parallel-ready --max-agents 3` | Task IDs in groups, serial tasks and conflict pairs |
| `inspect --snapshot --max-agents 3` | All of the above except holds and conflict pairs, and line coverage, proof freshness and request counts. Replaces the four queries. |
| Published event envelopes | [Protocol v1 observations](../../protocol/README.md) in graph order with the event's own context and timestamp |

`Snapshot.Current` describes Core's readiness checks during the poll.
`RecordedGates` and published audit events preserve historical decisions.
Without a report of line coverage it stays unknown, not switched off. A saved
handoff does not prove the sources still match. `SourceComparison` stays
`unknown` even when a tracked file changes without a graph update. There is no
resume recommendation.

The adapter reads the project manifest and committed head for binding, then
only event schema, ID, timestamp, kind, node and publication identity from the
active event directory. A `plan.models-reselected` event also names the
selection it replaced. Runs made under that selection keep their own policy
and stay attributable to the plan. The reader skips unrecognized kinds and
older events without committed context. It never projects command lines, plans,
owner names, guards, model selections, private recovery IDs, source content or
raw diagnostics. Generated graphs,
ready lists and report counts supply no verdict. Only `Snapshot.Observations`
uses the wire observation schema. Each event's `current` freshness describes
the publication check, independent of proof or handoff freshness.

With `CollectUsage` the reader also takes counts from Core's own run receipts
under the active selection. From 5.4, Core keeps an earlier receipt beside a
later equal result as `CHECK.CONTENT.json`. Such a file counts only if both
parts of its name match its content. Two receipts of one run count once.

## One snapshot per poll

A snapshot describes one committed state in a single reply. It checks what
`validate` checks, samples the sources twice and never writes. The reader asks
for it once per poll, adds no other query and mixes in nothing from an earlier
poll. `Snapshot.Atomic` tells which of the two ways was used.

| Reply | Result |
| --- | --- |
| `ok` | Accept. |
| `partial` | Accept and set `Omitted` for each cut list. The total is the rows plus the omitted ones. A null count stays unknown. |
| `retry`, `changed` | Discard the poll with `ErrChanged`. |
| `retry`, `unavailable` | `ErrUnsure` if something that the snapshot opens changed meanwhile, see [below](#failures-that-name-no-denial). Otherwise ask once more, then fail with `ErrInvalid`. |
| `unsupported` | Send the separate queries for the same binding. Remember the refusal for this build and plan revision. |
| Anything else | `ErrInvalid`. An unknown state, a wrong exit code, a contradiction or a damaged reply never leads to the other queries. |

A snapshot lists at most 16 rows of a kind. The recommendation uses only a
complete group. The reply has no list of holds or conflict pairs. Only a claim
that its executor reported as blocked counts as a hold, so `Omitted` names
both lists for every active plan. An archived plan still lists tasks that
could start after a restore. The reader ignores them. It also leaves the event
pages, their cursor and the revision digests alone. Published events come from
their files either way.

`Coverage` and `Proofs` are nil if the runtime does not report them.
`Activity` is nil without `ActivityDir` and `unsupported` if the runtime has no
such counts. Nothing is derived from a plan file, a repository setting or a
version.

| Field | Meaning |
| --- | --- |
| `Coverage.Required`, `Scope`, `Minimum` | What the plan or repository asks for |
| `Coverage.Reason`, `Evidence`, `Covered`, `Total` | Core's word for the present sources. Counts only from a completed measurement of exactly these sources. |
| `Coverage.Audit` | What Core's coverage writer once recorded. Empty if the last audit recorded no coverage, such as one by an older release. Another writer gives `unknown`. |
| `Proofs` | Primary nodes by freshness of their proof. Nil for a plan that binds no evidence to its sources. |
| `Activity` | Recorded model requests, accepted results and results without a request. Needs `ActivityDir`. Counts only, no cost. |

## Unfinished changes

A Pyramid Task command can be cut short. Core then keeps one of these files in
`.pyramid` until its owner finishes the change. The reader looks for them
before every inventory and around every guarded query. It fails with
`ErrRecovery` and names the command to run, but never runs it.

| File | Change | Effect of a Core read | Finished by |
| --- | --- | --- | --- |
| `model-runs/reselection.pending.json` | `models reselect`, from 5.4 | Finishes the change, which writes | `validate` |
| `local-v1/switch.json` | Storage move | Refuses | `storage recover` and its `--apply` |
| `history/transaction.json` | New history entry | Refuses | `history --repair` |

From 5.4, `validate` and `inspect` offer no option to leave the first file
alone. Each query to such a runtime therefore runs while this process shares
the existing `.pyramid/lock`. A repair needs that lock exclusively, so a query
cannot write even when the file appears after the check. The query is stopped
within 50 ms in that case. The child never receives the lock, and it is
released only after the child has exited. A snapshot never writes, but it fails
beside a writer and does not say so. It runs under the shared lock as well. Core
holds that lock itself while a snapshot reads, so a writer hardly waits longer.

| Situation | Result |
| --- | --- |
| Core is writing | `ErrBusy` after three retries 50 ms apart, even if one of the files above exists. A later poll succeeds. |
| No lock file | `ErrUnlocked`. The reader never creates it. Core's next change does. A snapshot goes ahead without it. |
| No working `flock` | `ErrScope` |
| Lock file that this user may not open | `ErrAccess`, see [below](#denied-access) |
| Released 5.3.0 | Reads without the lock, as before. It never repairs on a read. |

A Core writer waits for the current shared lock to be released. While the
daemon runs, each query has a deadline of six seconds, or twelve seconds
for a snapshot. A suspended daemon can hold the lock indefinitely. Resume it
with SIGCONT before stopping it normally. Never remove the lock file.
Two cases stay unprotected for the rest of a running query: `.pyramid` itself
is replaced by another interrupted copy, or this process is killed with
SIGKILL.

## Denied access

The result is `ErrAccess` if this user may not open something that a read
depends on. It is an `ErrScope` too, so check for it first. Nothing read earlier
can be confirmed then.

A query that fails can name the file. That counts only in one of these exact
forms, which were measured for every supported release:

| Reply with an exit code other than 0 | Form |
| --- | --- |
| Nothing on standard output, a traceback on standard error | Its first exception is `PermissionError: [Errno N] TEXT: 'PATH'` |
| A JSON object with `ok` false | `error` is `[Errno N] TEXT: 'PATH'` and nothing else, or that behind `Cannot inspect local recovery material: ` |

`N` is 13 or 1. `PATH` is in the checkout, in its repository or in the
checkpoints of its plan, or it is `CheckpointDir`. The same words in a plan, a
report, a file name or another error mean nothing. The file can be open again
when the query ends, and somebody can have written to it. The denial counts all
the same, and also before an unfinished change that turns up during the query.
Nothing of the reply is passed on.

The traceback check uses the first exception. A chained traceback with
permission denied only in a later exception can escape that check. The
supported Core versions produced single exceptions in the tests. Avoid
treating a quoted traceback in a project error as an operating system denial.

An unfinished or busy change ends a read before anything opens a file, and
Core does not always name one. After every other failure of a bind, poll or
probe the reader therefore tries to open what a read depends on, without
reading it.

Git has the same words for a repository that is damaged, gone or out of reach,
and may find another one above. The caller has approved this checkout before.
So `ErrAccess` is also the result if Git does not confirm it or does not answer
in time, or if a branch has a file but nobody can tell its commit.

| Below `.pyramid` | Counts | Does not count |
| --- | --- | --- |
| Files | `plan.json`, `state.json`, `project.json`, `head.json`, `baseline.json`, `assurance.json`, `history/head.json` and everything in `events`, `history/records`, `handoffs` and `reports` | `graph.json`, `ready.json`, `history/index.json`, files in `archives` |
| `lock` | From 5.4, with a snapshot, and to tell an unfinished change from a running one | Other reads of released 5.3.0 |
| `model-runs` | Receipts and estimates, with `CollectUsage` and a plan that selects models | Everything else |
| Directories | All of them, once a read gets as far as the inventory | |

- In this plan's checkpoint directory only the newest record of each task
  counts, `HASH.head`. Other checkpoints and other plans do not. Core opens the
  record only while its task is working, blocked or paused. That of any other
  task turns only a read that already failed into `ErrAccess`.
- A denied installation is `ErrRuntime`.
- A denied source file is no failure. Core answers that it cannot confirm the
  evidence bound to it, and that answer is current. A build with a snapshot
  answers in the same way if it may not open a checkpoint record. A public
  handoff can still appear when private checkpoint details are unavailable.
  The [refresh checks](../../internal/refresh/README.md#work-and-detection-bounds)
  decide when to ask Core again. Only Core reports the evidence it can confirm.

| In the Git repository | Counts | Does not count |
| --- | --- | --- |
| Checkout | `.git`, and for a linked worktree its record with `HEAD`, `gitdir`, `commondir` and the `worktrees` directory | The shared `HEAD` of a linked worktree, `index`, `logs`, `hooks`, `info` |
| Repository | Every directory that leads to it, `config`, `refs`, `packed-refs` and the file of the current branch with the directories above it | Other branches |
| Objects | The `objects` directory. With a snapshot, which measures changed lines against an earlier commit, also what is in it. | |

Objects borrowed from another repository and an included `config` can count as
well, but nobody looks at them.

These lists were measured by denying each file in turn. The integration suite
repeats that for the selected release and fails if a needed file is missing
from them or an unused one is in them.

Git, a snapshot and any answer can also have met a denial that is over when
they end, and do not say so. `Config.Needs`, `Revision.Depends` and
`Revision.Objects` name what counts, for a caller that compares these paths
around a read as the [scheduler](../../internal/refresh/README.md#collect-and-publish)
does. This package alone does not notice it. It does compare `config` and the
link files around each query, so an answer from a repository that was damaged
or redirected for a moment is `ErrChanged`. An answer with the coverage reason
`baseline_unavailable` needs the same care. Core says that both if the
repository does not have the commit and if Git could not get to it. No other
answer comes from the repository. The supported releases start no process and
open nothing in it for these queries, except for the coverage of changed lines.

### Failures that name no denial

Core can fail over a denied file without saying so, and that can be open again
when the query ends. If the same place was also written, no trace is left. The
result is then `ErrUnsure`. It does not claim a denial. It means that nothing
can be confirmed, neither this reply nor what was read earlier, and the caller
has to read again from the start. A denial that somebody did meet goes first.

| Failure of a query | Needs a change of |
| --- | --- |
| A snapshot with `retry`, `unavailable` | Anything that a snapshot opens below `.pyramid`: the files in the table above, those in the directories that Core opens by name, and the directories |
| `task.paused event references missing handoff ID` or `NODE: missing active handoff file for ID` | `handoffs/ID.json` or `handoffs` |
| `head event is missing: ID` | `events/ID.json` or `events` |
| `history record is missing: ID` | `history/records/ID.json`, `history/records` or `history` |
| `.pyramid/history exists without history/head.json` | `history/head.json` or `history` |

The last four count only as one of the errors that `validate` lists beside
`valid` false, or in the `error` of a failed `inspect` that begins with
`Project validation failed:`. All of these must hold:

- The file that Core missed is there when the query has ended. One that is gone
  was rightly missing.
- It or its directory changed while the query ran. A write anywhere else does
  not count, nor does a failure without any change.
- No Core command was writing. The shared lock rules that out. Without it, the
  reader looks for a running command, for another lock file and for another
  `head.json`, which every command publishes in the end. For the last four
  another `head.json` always means an ordinary change.

Which files Core calls missing depends on the version of Python. Up to 3.13
that is only a handoff, and Core names the denial of the other three. From 3.14
it calls all four missing. The reader does not look at the version.

A program that writes to one of these places without the lock, such as a sync
tool, can make Core fail for its own reasons. That looks the same and has the
same result. A snapshot never says what it missed. Deleting a required
handoff or head event during a snapshot that returns `retry/unavailable`
also gives `ErrUnsure`. The service withdraws the old reading and returns
`-32006` on the same registration until the file is restored and a full read
succeeds. Retries cannot recreate a missing file. A file already missing
before a stable read, or confirmed missing by a separate query, can leave
a previously valid reading `stale` with its original time.

From Python 3.14, `--continuation` leaves a checkpoint out if its directory is
denied, and succeeds. That is an answer. If the directory was written as well,
it looks like an ordinary checkpoint, which makes the caller discard the read.

## Isolation and limits

The reader uses explicit arguments, a clean environment and `/usr/bin/git`.
Python runs in the selected installation with bytecode writes and usage
recording disabled. A root marker and reciprocal linked-worktree pointers
prevent fallback to a parent checkout. The reader checks the Git identity,
runtime scripts, metadata and per-workspace checkpoint inventory before and
after queries and again after reading events. It compares device, inode, size
and change time and rejects links, multiply linked files and special files in
inventoried trees. A failed poll returns an error and an empty snapshot.
These consistency checks assume a trusted installation and local filesystem.
They cannot make several independent CLI calls an atomic filesystem transaction.

| Limit | Bound |
| --- | --- |
| Native queries | 1 with a snapshot, 2 if it was unavailable. Otherwise 2 for a closed or archived plan, 4 for active, 5 if a continuation needs rechecking. A plan revision without a snapshot adds the refused one once. Two usage texts once per installation. |
| Git reads | 1 at binding, then one per query plus two per poll |
| Deadline | 20 seconds per bind or poll, 12 seconds for a snapshot, 6 seconds for any other process, subject to a shorter caller deadline. Up to 2 seconds more for the last output of a process that has ended |
| Process output | 1 MiB each for stdout and stderr, with up to 8 MiB of stdout for each Git source query |
| Inventory | 20,000 entries, 32 levels and 8 MiB per file. The 64 MiB total applies separately to current project metadata, runtime scripts and this plan’s checkpoints. |
| Headers and Git pointers | 64 KiB each |

Only files below the direct `.pyramid/archives/` directory are excluded
from the project byte total. Monitor still checks their file types, sizes,
permissions on directories and changes during a read. They still count
toward the entry and depth limits. Neither Core nor the adapter opens
archived payloads for a live reading. A directory named `archives` under
`reports`, the runtime or a checkpoint directory gets no exemption.

## Reproduce

Run the standard-library tests on macOS or Linux with Go 1.25+ and Git.
The additional integration suite requires an explicitly selected, trusted
5.3.0 or 5.4.0 installation with its example assets and an absolute Python
path. Without `models reselect` it skips the interruption tests.

```sh
go vet ./...
go test -race ./...
PYRAMID_TEST_RUNTIME=/absolute/path/to/pyramid-task \
PYRAMID_TEST_PYTHON=/absolute/path/to/python3 \
go test -count=1 -race -tags integration -v ./adapter/pyramid
```

The fixture builder alone creates and changes disposable projects. The
adapter trace checks every command, arguments, working directory, query count
and environment. Polls compare inventories before and after. Real `models
reselect` runs are stopped before and after each of their writes, finished by
Core and repeated while the reader polls. The deterministic
replay expects one failure, one pass and a pause, with the audit currently
blocked and source freshness unknown. Adversarial cases delay a reply across
plan, checkpoint, branch and runtime changes, redirect metadata, and exercise
two linked worktrees with identical event IDs.

With the example assets of either release, expect 30 native queries and 45 Git
reads across active, archived, restored, working, checkpointed, paused and edited states of
the legacy plan. The candidate-bound plan takes 9 queries and 14 Git reads for
active and blocked states. A build with a snapshot needs 7 and 22, then 2 and
7. These totals include binding and exclude fixture setup and independent CLI
comparisons.

Two replays compare both ways of reading. `testdata/snapshots.jsonl` holds 44
replies of a build with a snapshot, recorded from synthetic projects without
paths or text. Release 5.3.0 wrote the audits in one of them. Their expected results are written out by hand. With such a
build the integration suite reads the same real project both ways and expects
equal answers, then changes files, checkpoints and the plan during a reply.

### Explaining readiness

Pyramid includes both locked dependents and explicit holds in
`blocked`. Keep that native count. The display can distinguish a hold
from a waiting dependency using the separate `holds` list. Only its
node references and the native `outcome` reference are projected.
A missing list leaves this distinction unknown. Ignore free-form reasons
and never treat a downstream lock alone as a request to interrupt work.

### Local sidebar projection

The live source sets `Config.Panel` to build a display-only directory during
the normal publication read. It reuses the plan, progress and event inputs
and selects node states from the matching state file. Only explicit local
requests receive display fields. These fields can include private plan
text and declared relative write scopes. The adapter never opens those
scopes. It keeps native IDs, ownership, run IDs and checkpoint keys out
of the projection.

A click can run one bounded, read-only inspection of task evidence, a
formal pause, the blocked queue or the parallel frontier. Ordinary refreshes
run none of these extra queries. The adapter checks the publication before
and after inspection. The live service checks the cursor and registration.
A saved step is historical guidance and does not authorize a resume.

Acceptance test counters come from a committed coverage report only when
Core's current reference and reason match its canonical content. An
unmatched report leaves the counters unavailable. The adapter never
collects coverage or executes the advertised tests.

Local display clients may also request independent measurements. The reader
checks the plan context, revision, graph version and Git commit in the bounded file
`.pyramid/local-v1/measurements.json` produced by `pyramid.py measure`.
A missing file is normal. Stale or malformed data cannot affect the gate.
Separately, the adapter can extract historical Vitest summaries from
digest-verified logs explicitly referenced by the current tasks. It reads
at most 128 files, 2 MiB each and 8 MiB overall. It never searches for
reports or sends log text to clients. Repeated runs are distinct rounds,
not additional tests in a single suite.

For [weekly reports](../../engine/weekly/), the collector retains numeric
test counts with the verified coverage event time or an independent run's
completion time. A scoped digest and the attempt number distinguish retries.
The collector reads no additional files. Undated log rounds stay in the
task view, and coverage samples and paths stay out of test history.
