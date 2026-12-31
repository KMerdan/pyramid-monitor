package pyramid

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

func TestVitestOnlyFullSummaries(t *testing.T) {
	text := strings.Join([]string{
		"Test Files 1 passed (1)",
		"command echo 'Tests  1 passed (1)'",
		"Tests  2 passed (2) PRIVATE",
		"Tests  1 pending (1)",
		"Tests  5 skipped (4)",
		"Tests  1 passed | 1 passed (2)",
		"Tests  1000000001 failed (1000000001)",
		"Tests  1 failed | 4 passed | 2 skipped (7)",
		" Tests  2 skipped (2)",
	}, "\n")
	log := parseVitest([]byte(text))
	if !log.malformed || !slices.Equal(log.rows, []TestCounts{{4, 1, 2}, {0, 0, 2}}) {
		t.Fatal("misread tests, diagnostics or file totals", log)
	}
	for _, binary := range []string{"\x00", "\xff"} {
		if len(parseVitest([]byte(text+binary)).rows) > 0 {
			t.Fatal("binary input produced test summaries")
		}
	}
}

func TestProofHistoryOnlyVerifiedReferences(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	const id = "PRIVATE-TASK"
	const data = "Tests  3 passed (3)"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	file := filepath.Join(root, proofDir, digest)
	good := saveProof(t, root, data)
	outside := filepath.Join(root, "outside")
	write(t, outside, data)
	redirected := strings.Replace(good, proofDir+digest, outside, 1)
	alias := strings.Replace(good, proofDir, proofDir+"../proof-artifacts/", 1)
	wrong := strings.Replace(good, digest, strings.Repeat("e", 64), 1)
	check := func(task, ref string) {
		t.Helper()
		h := newTestHistory(root)
		h.collect("scope", task, agentResult(id, ref))
		if rows, partial := h.rows(); len(rows) != 0 || !partial {
			t.Fatal("unverified reference accepted")
		}
	}
	check(id, redirected)
	check(id, alias)
	check(id, wrong)
	check("OTHER", good)
	write(t, file, "Tests  99 passed (99)")
	check(id, good)
	must(t, os.Remove(file))
	check(id, good)
	must(t, os.Symlink(outside, file))
	check(id, good)
	must(t, os.Remove(file))
	must(t, os.Link(outside, file))
	check(id, good)
	must(t, os.Remove(file))
	store := filepath.Dir(file)
	moved := filepath.Join(root, "redirected")
	must(t, os.Rename(store, moved))
	write(t, filepath.Join(moved, digest), data)
	must(t, os.Symlink(moved, store))
	check(id, good)
}

func TestProofHistoryBudgetsAndPerTaskOrdering(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	var log strings.Builder
	for i := 1; i <= maxRounds+4; i++ {
		fmt.Fprintf(&log, " Tests  %d passed (%d)\n", i, i)
	}
	first := saveProof(t, root, log.String())
	second := saveProof(t, root, "Tests  1 failed (1)")
	h := newTestHistory(root)
	h.collect("scope", "A", agentResult("A", first, first))
	rows, partial := h.rows()
	if !partial || len(rows) != maxRounds || rows[0].Round != 5 || rows[0].Passed != 5 || rows[maxRounds-1].Passed != maxRounds+4 {
		t.Fatal("truncation lost the original round numbers or recent evidence")
	}
	h.collect("scope", "B", agentResult("B", second))
	rows, partial = h.rows()
	if !partial || len(rows) != maxRounds || rows[0].Round != 6 || rows[maxRounds-1] != (TestRound{Task: plan.Reference("scope", "B"), Round: 1, Failed: 1}) {
		t.Fatal("a large proof obscured other tasks")
	}
	h = newTestHistory(root)
	h.remaining = int64(log.Len())
	h.collect("scope", "A", agentResult("A", first))
	h.collect("scope", "B", agentResult("B", first, second))
	rows, partial = h.rows()
	if !partial || h.remaining != 0 || len(rows) != maxRounds || rows[maxRounds-1].Passed != maxRounds+4 ||
		rows[maxRounds-1].Task != plan.Reference("scope", "B") {
		t.Fatal("shared evidence reread, counted twice or additional evidence read over budget")
	}
	h = newTestHistory(root)
	large := saveProof(t, root, strings.Repeat(" ", maxProofFile)+"\nTests  99 passed (99)")
	h.collect("scope", "A", agentResult("A", large, second))
	if rows, partial := h.rows(); !partial || len(rows) != 1 || rows[0].Failed != 1 {
		t.Fatal("file size cap")
	}
	h = newTestHistory(root)
	for i := range maxProofFiles {
		h.artifact(fmt.Sprintf("%064x", i))
	}
	h.collect("scope", "A", agentResult("A", second))
	if len(h.cache) != maxProofFiles || len(h.groups) != 0 || !h.partial {
		t.Fatal("unbounded proof reads")
	}
}
