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
imports=$(go list -f '{{range .Imports}}{{println .}}{{end}}' ./engine)
for pkg in $imports; do
    case "$pkg" in
        errors|fmt|strings|time) ;;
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
"$tmp/monitord" check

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
