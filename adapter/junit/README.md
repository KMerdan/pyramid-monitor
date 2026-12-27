# Standalone CI replay

Build once at the repository root using Go 1.25 or newer. The binary reads
complete JUnit XML reports supplied by the caller. It does not need Git, a
database, an installed plugin or a running service.

```sh
CGO_ENABLED=0 go build -o /tmp/monitor-junit ./cmd/monitor-junit
/tmp/monitor-junit alpha 2026-01-01T13:00:00Z \
  11 1 2026-01-01T10:00:00Z testdata/junit/alpha.xml \
  11 1 2026-01-01T10:00:00Z testdata/junit/alpha.xml \
  11 2 2026-01-01T11:00:00Z testdata/junit/retry.xml
/tmp/monitor-junit beta 2026-01-01T13:00:00Z \
  11 1 2026-01-01T10:00:00Z testdata/junit/beta.xml
```

Use an opaque project key and UTC cutoff followed by groups of four arguments.
Each group supplies a run key, attempt key, UTC completion time and regular
XML file. Retry times for one run must differ so the latest result is clear.
One invocation is one authorization scope. Supply the complete set of
attempts for offline replay. A changed report under the same attempt is
rejected as a conflict. Passing the same report again increments only the
replay count. Windowed analysis counts replays only for attempts whose
completion times fall within the requested dates and cutoff.

| Project | Attempt | Passed | Failed | Skipped | Change in failures |
| --- | --- | ---: | ---: | ---: | ---: |
| alpha | 1 | 1 | 1 | 1 | unavailable |
| alpha | 2 | 2 | 0 | 1 | −1 |
| beta | 1 | 3 | 0 | 0 | unavailable |

The latest attempt of each run contributes to current totals. All attempts
contribute to history. Expect six observation IDs for alpha and three for
beta. Workflow, agent, gate and token data are expressly unsupported.
CI results cannot establish project acceptance.

The reader projects `ci.test.finished` events onto the [v1 contract](../../protocol/README.md).
The run, attempt and case keys are scoped digests. Suite names, messages,
properties and output text never appear in the projection. When a report
is invalid the CLI keeps accepted reports, emits a scoped diagnostic with a
one-based index and exits nonzero. An empty suite has zero cases. A run
without any valid reports has a null report.

The accepted subset includes testsuite(s), testcase, skipped, failure, error,
properties and diagnostic streams. Supplied suite counts must agree. Repeated
case identities, unsupported elements, directives and truncated documents
are rejected. Limits per file are 4 MiB, 24 levels and 16,384 cases. An
invocation accepts up to 128 reports and 65,536 unique observations.

An optional XML declaration must come first and specify version 1.0. It can
include a UTF-8 encoding and then a standalone flag of `yes` or `no`. Single
or double quotes are accepted, including Python's
`<?xml version='1.0' encoding='utf-8'?>`.

Testcase `status`, `result` and `outcome` attributes must agree with each
other and with child result elements. Unsupported or conflicting markers
reject the whole attempt. A case with no outcome marker counts as passed.

| Attribute value | Meaning |
| --- | --- |
| `passed` | Passed |
| `failed`, `failure` | Failed, counted as a suite failure |
| `error` | Failed, counted as a suite error |
| `skipped`, `notrun`, `disabled`, `suppressed` | Skipped |
| `run`, `completed` | Execution state only. Child result elements still apply. |
