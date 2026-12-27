#!/bin/sh
# Run at the module root. This script does not install the service.
set -eu
export GOWORK=off
go version
unformatted=$(gofmt -l adapter cmd engine internal)
if [ -n "$unformatted" ]; then
    printf 'Run gofmt on:\n%s\n' "$unformatted" >&2
    exit 1
fi

# Keep the deterministic engine's import boundary explicit. Changes to this
# list must be reviewed alongside the new import.
imports=$(go list -f '{{range .Imports}}{{println .}}{{end}}' ./engine/...)
for pkg in $imports; do
    case "$pkg" in
        crypto/sha256|encoding/hex|encoding/json|errors|fmt|regexp|slices|strings|time|github.com/KMerdan/pyramid-monitor/engine) ;;
        *) echo "unexpected engine dependency: $pkg" >&2; exit 1 ;;
    esac
done

go vet ./...
go test ./...
go test -race ./...

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
CGO_ENABLED=0 go build -trimpath -o "$tmp/monitor" ./cmd/monitor
CGO_ENABLED=0 go build -trimpath -o "$tmp/monitord" ./cmd/monitord
CGO_ENABLED=0 go build -trimpath -o "$tmp/monitor-junit" ./cmd/monitor-junit
"$tmp/monitord" check

mkdir "$tmp/ci"
cp testdata/junit/alpha.xml testdata/junit/retry.xml testdata/junit/beta.xml "$tmp/ci/"
(
    cd "$tmp/ci"
    export PATH=/no-external-programs HOME="$tmp/ci"
    "$tmp/monitor-junit" alpha 2026-01-01T13:00:00Z \
        11 1 2026-01-01T10:00:00Z alpha.xml \
        11 1 2026-01-01T10:00:00Z alpha.xml \
        11 2 2026-01-01T11:00:00Z retry.xml > "$tmp/alpha"
    "$tmp/monitor-junit" beta 2026-01-01T13:00:00Z \
        11 1 2026-01-01T10:00:00Z beta.xml > "$tmp/beta"
)
grep -q '"observations":6,"replays":1' "$tmp/alpha"
grep -q '"failure_delta":-1' "$tmp/alpha"
grep -q '"observations":3,"replays":0' "$tmp/beta"
test "$(find "$tmp/ci" -mindepth 1 | wc -l)" -eq 3

# Replay in an otherwise empty directory. The CLI has no external commands
# available on PATH, and even its home directory is synthetic.
mkdir "$tmp/work"
cp testdata/day.json testdata/conflict.json "$tmp/work/"
(
    cd "$tmp/work"
    invoke() {
        PATH=/no-external-programs HOME="$tmp/work" "$tmp/monitor" analyze \
            -input "$1" -zone America/New_York -as-of 2026-03-08T20:00:00Z \
            -start 2026-03-08 -end 2026-03-09
    }
    if printf '{' | invoke - > "$tmp/malformed" 2> "$tmp/invalid"; then
        echo "malformed input should have failed" >&2
        exit 1
    fi
    invoke day.json > "$tmp/first"
    invoke - < day.json > "$tmp/second"
    if invoke conflict.json > "$tmp/output" 2> "$tmp/error"; then
        echo "conflicting replay should have failed" >&2
        exit 1
    fi
)
cmp testdata/day.expected.json "$tmp/first"
cmp "$tmp/first" "$tmp/second"
test ! -s "$tmp/malformed"
grep -q 'UTF-8 JSON' "$tmp/invalid"
test ! -s "$tmp/output"
grep -q "conflicting replay" "$tmp/error"
test "$(find "$tmp/work" -mindepth 1 | wc -l)" -eq 2
cmp testdata/day.json "$tmp/work/day.json"
cmp testdata/conflict.json "$tmp/work/conflict.json"
echo "Offline replay and no-write checks passed."

# A scheduler can replay a complete capture without an open desktop client.
# Keep both formats on one publication and leave the input directory intact.
mkdir "$tmp/weekly"
cp testdata/weekly/week.json "$tmp/weekly/"
(
    cd "$tmp/weekly"
    export PATH=/no-external-programs HOME="$tmp/weekly"
    weekly_report() {
        "$tmp/monitor" report -worktree PRIVATE-WORKTREE -input "$1" \
            -as-of 2026-03-09T05:00:00Z -zone America/New_York -format "$2"
    }
    weekly_report week.json json > "$tmp/week.json"
    weekly_report - markdown < week.json > "$tmp/week.md"
    weekly_report week.json both > "$tmp/both"
)
cmp testdata/weekly/week.expected.json "$tmp/week.json"
cmp testdata/weekly/week.expected.md "$tmp/week.md"
grep -q '"markdown":' "$tmp/both"
if grep -Eq 'PRIVATE|CTX-|1234567|worktree_id|cursor' "$tmp/both"; then
    echo "weekly report exposed private metadata" >&2
    exit 1
fi
test "$(find "$tmp/weekly" -mindepth 1 | wc -l)" -eq 1
cmp testdata/weekly/week.json "$tmp/weekly/week.json"
echo "Weekly JSON, Markdown, redaction and no-write checks passed."
