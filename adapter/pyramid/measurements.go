package pyramid

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

// Measurement is an independently imported run. These observations are
// informational only. They never supply a coverage gate or change readiness.
type Measurement struct {
	runDigest   string               // Full scoped identity before the display projection.
	RunID       string               `json:"run_id"`
	Attempt     uint64               `json:"attempt"`
	CompletedAt string               `json:"completed_at"`
	Task        string               `json:"task,omitempty"`
	Tests       *MeasurementTests    `json:"tests,omitempty"`
	Coverage    *MeasurementCoverage `json:"coverage,omitempty"`
}

type MeasurementTests struct {
	Format  string `json:"format"`
	Passed  uint64 `json:"passed"`
	Failed  uint64 `json:"failed"`
	Skipped uint64 `json:"skipped"`
}

type MeasurementCoverage struct {
	Files     uint64   `json:"files"`
	Format    string   `json:"format"`
	Scope     string   `json:"scope"`
	Base      string   `json:"base,omitempty"`
	Covered   uint64   `json:"covered"`
	Total     uint64   `json:"total"`
	Uncovered []string `json:"uncovered"`
}

type measurementFile struct {
	ContextID string        `json:"context_id,omitempty"`
	Schema    string        `json:"schema"`
	Plan      string        `json:"plan_id"`
	Revision  int           `json:"revision"`
	Graph     int           `json:"graph_version"`
	Commit    string        `json:"commit"`
	Runs      []Measurement `json:"runs"`
}

const measurementLimit = 1_000_000_000

var runKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
var taskKey = regexp.MustCompile(`^[A-Z][A-Z0-9-]{0,127}$`)

func (t MeasurementTests) valid() bool {
	return (t.Format == "junit" || t.Format == "vitest") &&
		max(t.Passed, t.Failed, t.Skipped) <= measurementLimit && t.Passed+t.Failed+t.Skipped > 0
}

func (c MeasurementCoverage) valid() bool {
	if c.Files == 0 || c.Files > 2048 || c.Format != "lcov" || c.Covered > c.Total || c.Total > measurementLimit ||
		c.Uncovered == nil || len(c.Uncovered) > 20 || uint64(len(c.Uncovered)) > c.Total-c.Covered {
		return false
	}
	if !(c.Scope == "project" && c.Base == "" || c.Scope == "changed" && commitID.MatchString(c.Base)) {
		return false
	}
	seen := map[string]bool{}
	for _, example := range c.Uncovered {
		if len(example) > 240 || seen[example] {
			return false
		}
		path, line, ok := strings.Cut(example, ":")
		parts := strings.Split(path, "/")
		n, err := strconv.ParseUint(line, 10, 32)
		if !ok || !fs.ValidPath(path) || path == "." ||
			slices.Contains(parts, ".git") || slices.Contains(parts, ".pyramid") ||
			strings.HasPrefix(path, "~") || strings.Contains(path, `\`) ||
			strings.IndexFunc(path, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 ||
			err != nil || n == 0 || len(line) > 9 || strings.HasPrefix(line, "0") {
			return false
		}
		seen[example] = true
	}
	return true
}

// A duplicate, unknown, misspelled or missing field must never turn into a
// measured zero. Compare the decoded shape, accepting any JSON field order.
func (m *measurementFile) decode(data []byte) bool {
	if decode(data, m) != nil {
		return false
	}
	roundTrip, err := json.Marshal(m)
	var a, b any
	return err == nil && json.Unmarshal(data, &a) == nil && json.Unmarshal(roundTrip, &b) == nil &&
		reflect.DeepEqual(a, b) && m.Schema == "pyramid-measurements-v1" && key.MatchString(m.Plan) &&
		m.Revision > 0 && m.Graph > 0 && (m.ContextID == "" || contextID.MatchString(m.ContextID)) && commitID.MatchString(m.Commit) && len(m.Runs) > 0 && len(m.Runs) <= 32
}

func (r *Reader) measurements(v *Snapshot, observed time.Time) ([]Measurement, string) {
	path := filepath.Join(r.config.Root, ".pyramid", "local-v1", "measurements.json")
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil, ""
	}
	if !canonical(filepath.Dir(path)) {
		return nil, "invalid"
	}
	data, _, err := readFile(path, 256<<10)
	var m measurementFile
	if err != nil || !m.decode(data) {
		return nil, "invalid"
	}
	if m.Plan != v.Context.PlanID || m.Revision != v.Context.PlanRevision ||
		m.Graph != v.Context.GraphVersion || m.ContextID == "" || m.ContextID != v.Context.ContextID || m.Commit != v.Revision.Commit {
		return nil, "stale"
	}
	// Reject duplicate runs (including any aliases that collide) and
	// records out of order. Core retains the highest attempt per run.
	seen := map[string]bool{}
	for i := range m.Runs {
		x := &m.Runs[i]
		t, err := time.Parse(time.RFC3339, x.CompletedAt)
		if !runKey.MatchString(x.RunID) || x.Attempt == 0 || x.Attempt > 1_000_000 ||
			err != nil || t.Year() == 0 || t.UTC().Format(time.RFC3339) != x.CompletedAt || t.After(observed) ||
			(x.Coverage == nil && x.Tests == nil) || x.Tests != nil && !x.Tests.valid() || x.Coverage != nil && !x.Coverage.valid() {
			return nil, "invalid"
		}
		observed = t
		if x.Task != "" {
			task := plan.Reference(v.WorktreeID, x.Task)
			if !taskKey.MatchString(x.Task) || v.names[task] != x.Task {
				return nil, "invalid"
			}
			x.Task = task
		}
		x.runDigest = measurementRun(v.WorktreeID, v.Context, m.Commit, x.RunID)
		x.RunID = plan.Reference(v.WorktreeID, "run:"+x.RunID)
		if seen[x.RunID] {
			return nil, "invalid"
		}
		seen[x.RunID] = true
	}
	return m.Runs, ""
}
