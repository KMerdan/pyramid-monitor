package offline_test

import (
	"strings"
	"testing"
	"testing/iotest"

	"github.com/KMerdan/pyramid-monitor/internal/offline"
)

const valid = `{"schema":"monitor-analysis-input-v1","worktree_id":"wt_a","observations":[{"source":"ci","id":"42","type":"run","time":"2026-02-01T01:02:03Z"}]}`

func TestDecode(t *testing.T) {
	in, err := offline.Decode(iotest.OneByteReader(strings.NewReader(valid)))
	if err != nil || len(in.Observations) != 1 || in.WorktreeID != "wt_a" || in.Observations[0].ID != "42" {
		t.Fatalf("got %+v, %v", in, err)
	}
}

func TestRejectInvalidJSONShape(t *testing.T) {
	replace := func(a, b string) string { return strings.Replace(valid, a, b, 1) }
	for name, raw := range map[string]string{
		"empty":               "",
		"not object":          "[]",
		"oversize":            strings.Repeat(" ", 1<<20) + valid,
		"bad encoding":        replace("42", "\xff"),
		"trailing":            valid + valid,
		"missing":             replace(`"id":"42",`, ""),
		"wrong case":          replace("source", "Source"),
		"repeated key":        replace(`"id":`, `"id":"42","id":`),
		"repeated worktree":   replace(`"worktree_id":`, `"worktree_id":"wt_b","worktree_id":`),
		"unexpected":          replace(`"id":`, `"extra":"PRIVATE","id":`),
		"unexpected number":   replace(`"42"`, "42"),
		"null array":          `{"schema":"monitor-analysis-input-v1","worktree_id":"wt_a","observations":null}`,
		"bad time":            replace("03Z", "79Z"),
		"offset timestamp":    replace("03Z", "03+00:00"),
		"truncated precision": replace("03Z", "03.1234567891Z"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := offline.Decode(strings.NewReader(raw))
			if err == nil || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatalf("wanted safe failure, got %v", err)
			}
		})
	}
}
