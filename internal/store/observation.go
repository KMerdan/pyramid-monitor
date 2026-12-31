package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/KMerdan/pyramid-monitor/protocol"
)

var (
	runPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	keyPattern     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)
	instantPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$`)
	contextPattern = regexp.MustCompile(`^CTX-[A-F0-9]{32}$`)
)

type object = map[string]any

func text(value any) string {
	s, _ := value.(string)
	return s
}

// Match exact field names. encoding/json's struct decoding also accepts
// case-insensitive alternatives and nulls for non-nullable fields.
func fields(obj object, required, optional string) bool {
	if obj == nil {
		return false
	}
	req, opt := strings.Fields(required), strings.Fields(optional)
	for _, name := range req {
		if _, ok := obj[name]; !ok {
			return false
		}
	}
	for name, value := range obj {
		if value == nil || (!slices.Contains(req, name) && !slices.Contains(opt, name)) {
			return false
		}
	}
	return true
}

func instant(v any) (time.Time, bool) {
	s := text(v)
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil && instantPattern.MatchString(s)
}

func integer(v any, min, max uint64) bool {
	number, ok := v.(json.Number)
	n, err := strconv.ParseUint(string(number), 10, 64)
	return ok && err == nil && min <= n && n <= max
}

// Summary rows carry bounded counters for one attempt. The digest and
// attempt also form the occurrence ID, preventing a second ID for a retry.
func testSummary(obj, prov, data object) bool {
	if obj["source"] != "pyramid.tests" || obj["type"] != "pyramid.test.summary" || obj["pyramid"] != nil ||
		!fields(prov, "adapter basis", "") || !fields(data, "run attempt passed failed skipped", "") ||
		!runPattern.MatchString(text(data["run"])) || !integer(data["attempt"], 1, 1_000_000) ||
		obj["id"] != text(data["run"])+"."+data["attempt"].(json.Number).String() {
		return false
	}
	limit := uint64(1_000_000_000)
	core := prov["adapter"] == "pyramid" && prov["basis"] == "published"
	if core {
		if !integer(data["attempt"], 1, 1) {
			return false
		}
		limit = 1 << 40
	} else if prov["basis"] != "measured" || prov["adapter"] != "junit" && prov["adapter"] != "vitest" {
		return false
	}
	nonempty := false
	for _, name := range []string{"passed", "failed", "skipped"} {
		if !integer(data[name], 0, limit) {
			return false
		}
		nonempty = nonempty || data[name].(json.Number).String() != "0"
	}
	return core || nonempty
}

func evidence(obj object) bool {
	prov, _ := obj["provenance"].(object)
	data, _ := obj["data"].(object)
	if obj["source"] == "pyramid.tests" || obj["type"] == "pyramid.test.summary" {
		return testSummary(obj, prov, data)
	}
	if !fields(prov, "adapter basis", "attempt_id evidence_id") ||
		!slices.Contains([]string{"published", "measured", "estimated"}, text(prov["basis"])) ||
		!fields(data, "", "subject phase outcome input_tokens output_tokens") || len(data) == 0 {
		return false
	}
	for _, name := range []string{"adapter", "attempt_id", "evidence_id"} {
		if v, ok := prov[name]; ok && !keyPattern.MatchString(text(v)) {
			return false
		}
	}
	for name, v := range data {
		switch name {
		case "subject":
			if !keyPattern.MatchString(text(v)) {
				return false
			}
		case "phase":
			if !slices.Contains([]string{"plan", "execute", "test", "audit", "advise"}, text(v)) {
				return false
			}
		case "outcome":
			if !slices.Contains([]string{"implemented", "passed", "failed", "pending", "skipped"}, text(v)) {
				return false
			}
		default:
			if !integer(v, 0, 1<<53-1) {
				return false
			}
		}
	}
	if raw, ok := obj["pyramid"]; ok {
		p, _ := raw.(object)
		if !fields(p, "plan_id plan_revision graph_version context_id", "") ||
			!keyPattern.MatchString(text(p["plan_id"])) || !contextPattern.MatchString(text(p["context_id"])) ||
			!integer(p["plan_revision"], 1, ^uint64(0)) || !integer(p["graph_version"], 1, ^uint64(0)) {
			return false
		}
	}
	return true
}

func extensions(obj object) bool {
	if raw, ok := obj["extensions"]; ok {
		ext, ok := raw.(object)
		if !ok || len(ext) > 16 {
			return false
		}
		for name, v := range ext {
			if _, ok := v.(bool); !ok || !keyPattern.MatchString(name) {
				return false
			}
		}
	}
	return true
}

type event struct {
	id        string
	body      []byte
	immutable [32]byte
}

func decode(raw json.RawMessage, binding, source string) (event, bool) {
	if protocol.WriteFrame(io.Discard, raw) != nil {
		return event{}, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var obj object
	if d.Decode(&obj) != nil || !fields(obj,
		"schema worktree_id source id type time observed_at provenance freshness data", "pyramid extensions") ||
		obj["schema"] != "monitor-observation-v1" || obj["worktree_id"] != binding || obj["source"] != source ||
		!keyPattern.MatchString(text(obj["id"])) || !keyPattern.MatchString(text(obj["type"])) ||
		!slices.Contains([]string{"current", "stale", "unknown"}, text(obj["freshness"])) || !evidence(obj) || !extensions(obj) {
		return event{}, false
	}
	occurred, ok := instant(obj["time"])
	if observed, valid := instant(obj["observed_at"]); !ok || !valid || source == "pyramid.tests" && occurred.After(observed) {
		return event{}, false
	}
	body, _ := json.Marshal(obj)
	// Only observation metadata may vary on retransmission. Compare evidence,
	// context and the occurrence instant before projecting to engine fields.
	delete(obj, "observed_at")
	delete(obj, "freshness")
	obj["time"] = occurred.Format(time.RFC3339Nano)
	immutable, _ := json.Marshal(obj)
	return event{id: text(obj["id"]), body: body, immutable: sha256.Sum256(immutable)}, true
}
