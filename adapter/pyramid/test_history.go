package pyramid

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

// TestRound is one Vitest summary from the current task's saved proof.
// Round is its position in task-local evidence order, starting at one.
// An expected failing run can be part of a proof. Never sum these rows or
// use them to determine a current result or gate.
type TestRound struct {
	Task                    string
	Round                   uint64
	Passed, Failed, Skipped uint64
}

const (
	proofDir      = ".pyramid/reports/proof-artifacts/"
	maxRounds     = 128
	maxProofFiles = 128
	maxProofBytes = 8 << 20
	maxProofFile  = 2 << 20
)

type proofArtifact struct{ Path, SHA256 string }

type testHistory struct {
	dir       string
	remaining int64
	cache     map[string]vitestLog
	groups    [][]TestRound
	partial   bool
}

func newTestHistory(root string) *testHistory {
	return &testHistory{dir: filepath.Join(root, proofDir), remaining: maxProofBytes, cache: map[string]vitestLog{}}
}

func (h *testHistory) collect(scope, task string, raw json.RawMessage) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return
	}
	var result struct {
		Schema, Task, Outcome string
		Proofs                []struct {
			Run struct {
				Observations []struct{ Artifacts []proofArtifact }
			}
		}
	}
	if json.Unmarshal(raw, &result) != nil || result.Schema != "agent-result-v1" || result.Task != task || result.Outcome != "implemented" {
		h.partial = true
		return
	}
	id := plan.Reference(scope, task)
	var rows []TestRound
	var round uint64
	seen := map[string]bool{}
	for _, p := range result.Proofs {
		for _, o := range p.Run.Observations {
			for _, a := range o.Artifacts {
				if !checkpointID.MatchString(a.SHA256) || a.Path != proofDir+a.SHA256 {
					h.partial = true
					continue
				}
				if seen[a.SHA256] {
					continue
				}
				seen[a.SHA256] = true
				log := h.artifact(a.SHA256)
				round += log.omitted
				for _, t := range log.rows {
					round++
					rows = append(rows, TestRound{id, round, t.Passed, t.Failed, t.Skipped})
				}
				if len(rows) > maxRounds {
					h.partial = true
					rows = rows[len(rows)-maxRounds:]
				}
			}
		}
	}
	if len(rows) > 0 {
		if len(h.groups) == maxRounds {
			h.partial = true
			return
		}
		h.groups = append(h.groups, rows)
	}
}

// Only the digest is used to address a regular file in Core's proof store.
// Cache even failed reads for this publication. Repeated references across
// tasks never require a second read.
func (h *testHistory) artifact(digest string) vitestLog {
	if log, ok := h.cache[digest]; ok {
		return log
	}
	var log vitestLog
	if len(h.cache) >= maxProofFiles {
		h.partial = true
		return log
	}
	h.cache[digest] = log
	if !canonical(h.dir) {
		h.partial = true
		return log
	}
	b, _, err := readFile(filepath.Join(h.dir, digest), min(h.remaining, maxProofFile))
	h.remaining -= int64(len(b))
	if err != nil || len(b) == 0 || fmt.Sprintf("%x", sha256.Sum256(b)) != digest {
		h.partial = true
		return log
	}
	log = parseVitest(b)
	h.partial = h.partial || log.omitted > 0 || log.malformed
	h.cache[digest] = log
	return log
}

// Allocate one latest round per task before filling remaining slots. Emit
// tasks in plan order and their retained rounds in original evidence order.
func (h *testHistory) rows() ([]TestRound, bool) {
	total := 0
	for _, g := range h.groups {
		total += len(g)
	}
	take := make([]int, len(h.groups))
	for slots := min(total, maxRounds); slots > 0; {
		for i, g := range h.groups {
			if take[i] < len(g) && slots > 0 {
				take[i]++
				slots--
			}
		}
	}
	var rows []TestRound
	for i, g := range h.groups {
		rows = append(rows, g[len(g)-take[i]:]...)
	}
	return rows, h.partial || total > maxRounds
}

var (
	ansiStyle  = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	testsLine  = regexp.MustCompile(`^Tests[ \t]+(.+?)[ \t]+\(([1-9][0-9]{0,9})\)$`)
	testsField = regexp.MustCompile(`^\s*(0|[1-9][0-9]{0,9})\s+(passed|failed|skipped)\s*$`)
)

type vitestLog struct {
	rows      []TestCounts
	omitted   uint64
	malformed bool
}

func parseVitest(data []byte) vitestLog {
	var log vitestLog
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return log
	}
	for line := range bytes.Lines(data) {
		if len(line) > 1024 || !bytes.Contains(line, []byte("Tests")) {
			continue
		}
		line = bytes.TrimSpace(ansiStyle.ReplaceAll(line, nil))
		m := testsLine.FindSubmatch(line)
		if m == nil {
			continue
		}
		t, ok := vitestCounts(string(m[1]), string(m[2]))
		if !ok {
			log.malformed = true
			continue
		}
		if len(log.rows) < maxRounds {
			log.rows = append(log.rows, t)
		} else {
			log.rows[log.omitted%maxRounds] = t
			log.omitted++
		}
	}
	if n := log.omitted % maxRounds; n > 0 {
		log.rows = slices.Concat(log.rows[n:], log.rows[:n])
	}
	return log
}

func vitestCounts(fields, total string) (TestCounts, bool) {
	var c TestCounts
	counts := map[string]*uint64{"passed": &c.Passed, "failed": &c.Failed, "skipped": &c.Skipped}
	for part := range strings.SplitSeq(fields, "|") {
		m := testsField.FindStringSubmatch(part)
		if m == nil || counts[m[2]] == nil {
			return TestCounts{}, false
		}
		n, _ := strconv.ParseUint(m[1], 10, 64)
		if n > measurementLimit {
			return TestCounts{}, false
		}
		*counts[m[2]] = n
		delete(counts, m[2])
	}
	sum, _ := strconv.ParseUint(total, 10, 64)
	return c, c.Passed+c.Failed+c.Skipped == sum
}
