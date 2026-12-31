package weekly

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	ledger "github.com/KMerdan/pyramid-monitor/engine/usage"
	"github.com/KMerdan/pyramid-monitor/engine/weekly"
	"github.com/KMerdan/pyramid-monitor/internal/service"
)

const ResultSchema = "monitor-weekly-report-v1"

type report struct {
	Schema     string                    `json:"schema"`
	Window     service.Window            `json:"window"`
	Start      time.Time                 `json:"start_utc"`
	End        time.Time                 `json:"end_utc"`
	AsOf       time.Time                 `json:"as_of"`
	Freshness  string                    `json:"freshness"`
	Empty      bool                      `json:"empty"`
	Incomplete bool                      `json:"incomplete"`
	Observed   *time.Time                `json:"status_observed_at"`
	GitHead    *string                   `json:"observed_git_head"`
	Metrics    map[string]service.Metric `json:"metrics"`
	Markdown   string                    `json:"markdown,omitempty"`
}

var ErrReport = errors.New("unrecognized or incomplete report format")

// Write renders a single reading. Copy only fixed report metrics. Neither a
// service cursor nor a new peer's extra metric names are safe to publish.
func Write(out io.Writer, format string, w service.Window, s service.Snapshot) error {
	start, end, ok := w.Bounds()
	if !ok || !s.Valid() {
		return ErrReport
	}
	keys, _ := (Publication{}).metrics(weekly.Activity{}, ledger.Report{}, 0)
	for name := range keys {
		q, present := s.Metrics[name]
		if !present {
			return ErrReport
		}
		keys[name] = q
	}
	for prefix, names := range map[string][]string{
		"core_qa.":     {"attempts", "passed", "failed", "skipped"},
		"measured_qa.": {"runs", "attempts", "passed", "failed", "skipped"},
	} {
		added := 0
		for _, name := range names {
			if q, present := s.Metrics[prefix+name]; present {
				keys[prefix+name] = q
				added++
			}
		}
		if added != 0 && added != len(names) {
			return ErrReport
		}
	}
	r := report{Schema: ResultSchema, Window: w, Start: start.UTC(), End: end.UTC(), AsOf: s.AsOf.UTC(), Freshness: s.Freshness, Metrics: keys}
	for name, flag := range map[string]*bool{"window.empty": &r.Empty, "window.incomplete": &r.Incomplete} {
		v := keys[name]
		if v.State != "known" || *v.Value > 1 {
			return ErrReport
		}
		*flag = *v.Value == 1
	}
	if q := keys["current.observed_ms"]; q.State == "known" {
		at := time.UnixMilli(int64(*q.Value)).UTC()
		if at.After(r.AsOf) {
			return ErrReport
		}
		r.Observed = &at
	}
	if q := keys["current.git_head_48"]; q.State == "known" {
		if *q.Value >= 1<<48 || r.Observed == nil || r.Freshness != "current" {
			return ErrReport
		}
		head := fmt.Sprintf("%012x", *q.Value)
		r.GitHead = &head
	}
	switch format {
	case "markdown":
		_, err := io.WriteString(out, r.markdown())
		return err
	case "both":
		r.Markdown = r.markdown()
	case "json":
	default:
		return ErrReport
	}
	return json.NewEncoder(out).Encode(r)
}

func (r report) value(key string) string {
	q := r.Metrics[key]
	if q.Value == nil {
		return "unknown (" + strings.ReplaceAll(q.Reason, "_", " ") + ")"
	}
	s := strconv.FormatUint(*q.Value, 10)
	if q.State == "partial" {
		s += " (partial)"
	}
	return s
}

func (r report) markdown() string {
	var b strings.Builder
	write := func(template string, items ...any) { fmt.Fprintf(&b, template, items...) }
	v := r.value
	write("# Weekly report\n\n%s to %s (exclusive) in %s. Cutoff %s.\n\n", r.Window.Start, r.Window.End, r.Window.TimeZone, r.AsOf.Format(time.RFC3339Nano))
	if r.Empty {
		write("**Empty interval.** No occurrences were recorded.\n\n")
	}
	if r.Incomplete {
		write("**Incomplete interval.** Some evidence was unavailable or outside the cutoff.\n\n")
	}
	if v("window.cut_short") == "1" {
		write("The cutoff precedes the end of the interval.\n\n")
	}
	if v("history.starts_late") == "1" {
		write("The available history does not establish a baseline at the start of this interval.\n\n")
	}
	write("## Interval activity\n\n")
	write("| Measure | Count |\n| --- | ---: |\n")
	for _, row := range [][2]string{
		{"Observations", "events"}, {"Distinct tasks touched", "activity.tasks"}, {"Distinct tasks delivered", "activity.delivered"},
		{"Implementation submissions", "activity.submissions"}, {"Block events", "activity.blocked"}, {"Reopens", "activity.reopened"},
		{"Distinct tasks reopened after submission", "activity.reworked"}, {"Replans", "activity.replans"}, {"Restorations", "activity.restores"},
		{"QA attempts", "qa.attempts"}, {"Tests passed", "qa.passed"}, {"Tests failed", "qa.failed"}, {"Tests skipped", "qa.skipped"},
		{"Audits pending", "audit.pending"}, {"Audits passed", "audit.passed"}, {"Audits failed", "audit.failed"},
	} {
		write("| %s | %s |\n", row[0], v(row[1]))
	}
	write("\nDelivery counts distinct tasks submitted for implementation review. Each test attempt retains its own results.\n\n")
	if _, found := r.Metrics["core_qa.attempts"]; found {
		write("## Core test reports\n\nReports linked to the coverage gate at collection time. Each recorded attempt contributes its results.\n\n")
		write("- Attempts %s, passed %s, failed %s, skipped %s\n\n", v("core_qa.attempts"), v("core_qa.passed"), v("core_qa.failed"), v("core_qa.skipped"))
	}
	if _, found := r.Metrics["measured_qa.attempts"]; found {
		write("## Independent test reports\n\nOnly the highest observed test attempt per run in this interval contributes results. These reports cannot satisfy a gate.\n\n")
		write("- Runs %s, observed attempts %s, passed %s, failed %s, skipped %s\n\n", v("measured_qa.runs"), v("measured_qa.attempts"), v("measured_qa.passed"), v("measured_qa.failed"), v("measured_qa.skipped"))
	}
	write("## Current status\n\n")
	if r.Observed == nil {
		write("No status was observed by the cutoff.\n\n")
	} else {
		write("Observed %s (%s) at plan revision %s.\n\n", r.Observed.Format(time.RFC3339Nano), r.Freshness, v("current.plan_revision"))
	}
	write("- Implemented tasks %s\n- Verified tasks %s\n- Currently blocked nodes %s\n", v("current.implemented"), v("current.verified"), v("current.blocked"))
	write("- Acceptance criteria in basis points %s\n- Test coverage in basis points %s\n", v("current.criteria_bp"), v("current.coverage_bp"))
	write("- Current proof %s\n- Release %s\n", v("current.proof"), v("current.released"))
	if r.GitHead != nil {
		write("- Observed Git HEAD `%s`. Historical audits do not establish approval for this commit.\n", *r.GitHead)
	} else {
		write("- Observed Git HEAD unknown\n")
	}
	write("\n## Interval usage\n\n")
	write("| Group | Measured tokens | Estimated tokens |\n| --- | ---: | ---: |\n")
	for _, key := range []string{"", "plan", "execute", "test", "audit", "advise", "role.plan", "role.execute", "role.check", "role.advise"} {
		label, suffix := "Total", ""
		if key != "" {
			label, suffix = "Stage "+key, "."+key
			if role, ok := strings.CutPrefix(key, "role."); ok {
				label = "Role " + role
			}
		}
		write("| %s | %s | %s |\n", label, v("usage.measured_tokens"+suffix), v("usage.estimated_tokens"+suffix))
	}
	write("\nStage and role group the same evidence. Keep estimates and document tokens separate from measurements.\n\n")
	write("- Requests %s, turns %s, retries %s\n", v("usage.requests"), v("usage.turns"), v("usage.retries"))
	write("- Unassigned measured tokens %s, document tokens %s\n", v("usage.unassigned_tokens"), v("usage.document_tokens"))
	write("\n## Evidence limits\n\n")
	write("- Observations before this interval %s\n", v("history.before_start"))
	write("- Interval workflow events outside the current history %s\n", v("history.outside_current"))
	write("- Missing versions in the current history %s\n", v("history.missing_versions"))
	write("- Unlinked task events %s, reopens without an earlier submission %s\n", v("activity.unlinked_tasks"), v("activity.unlinked_reopens"))
	write("- Rejected observations in saved history %s, excluded usage observations %s\n", v("history.rejected"), v("usage.excluded"))
	return b.String()
}
