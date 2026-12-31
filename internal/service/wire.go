package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/offline"
	"github.com/KMerdan/pyramid-monitor/internal/store"
	"github.com/KMerdan/pyramid-monitor/protocol"
	"github.com/KMerdan/pyramid-monitor/protocol/plan"
)

const rpcTimeout = 4 * time.Second

type fault struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (f *fault) Error() string { return f.Message }

var (
	parseError         = &fault{-32700, "parse_error"}
	invalidRequest     = &fault{-32600, "invalid_request"}
	unknownMethod      = &fault{-32601, "unknown_method"}
	invalidParams      = &fault{-32602, "invalid_params"}
	internalError      = &fault{-32603, "internal_error"}
	unsupportedVersion = &fault{-32001, "unsupported_version"}
	denied             = &fault{-32002, "scope_denied"}
	expired            = &fault{-32003, "resync_required"}
	cancelled          = &fault{-32004, "cancelled"}
	duplicateID        = &fault{-32005, "duplicate_id"}
	unavailable        = &fault{-32006, "unavailable"}
)

func failure(err error) *fault {
	switch {
	case errors.Is(err, store.ErrScope), errors.Is(err, store.ErrState):
		return denied
	case errors.Is(err, store.ErrCursor):
		return expired
	case errors.Is(err, context.Canceled):
		return cancelled
	default:
		return unavailable
	}
}

type object map[string]json.RawMessage

// ReadFrame already rejects repeated keys. Match exact case and shape as
// well. Decoding directly into a Go struct also accepts case variants.
func (o object) has(fields ...string) bool {
	if len(o) != len(fields) {
		return false
	}
	for _, field := range fields {
		if o[field] == nil || string(o[field]) == "null" {
			return false
		}
	}
	return true
}

func (o object) str(field string) string {
	var v string
	if json.Unmarshal(o[field], &v) != nil {
		return ""
	}
	return v
}

func decode(raw json.RawMessage) object {
	var o object
	if json.Unmarshal(raw, &o) != nil {
		return nil
	}
	return o
}

type request struct {
	selection                             string
	details, measurements                 bool
	minor                                 uint16
	id, method, scope, after, sub, target string
	window                                Window
	asOf                                  time.Time
	issue                                 *fault
}

func parse(raw json.RawMessage) request {
	body := decode(raw)
	r := request{id: body.str("id"), method: body.str("method")}
	p := decode(body["params"])
	if body.str("jsonrpc") != "2.0" || !body.has("jsonrpc", "id", "method", "params") ||
		!key.MatchString(r.id) || r.method == "" || p == nil {
		if !key.MatchString(r.id) {
			r.id = ""
		}
		if body.str("jsonrpc") == "2.0" && r.method == "monitor.cancel" && body.has("jsonrpc", "method", "params") &&
			p.has("request_id") && key.MatchString(p.str("request_id")) {
			r.target = p.str("request_id")
			return r
		}
		r.issue = invalidRequest
		return r
	}
	valid := false
	r.scope = p.str("worktree_id")
	switch r.method {
	case "monitor.hello":
		var major, minor uint16
		valid = p.has("major", "minor") && json.Unmarshal(p["major"], &major) == nil &&
			json.Unmarshal(p["minor"], &minor) == nil && major > 0
		r.minor = min(minor, 1)
		if valid && major != 1 {
			r.issue = unsupportedVersion
		}
	case "monitor.snapshot":
		r.measurements = p.has("worktree_id", "details", "measurements") && string(p["measurements"]) == "true"
		r.details = (r.measurements || p.has("worktree_id", "details")) && string(p["details"]) == "true"
		valid = (r.details || p.has("worktree_id")) && key.MatchString(r.scope)
	case "monitor.inspect":
		r.after, r.selection = p.str("after"), p.str("selection")
		valid = p.has("worktree_id", "after", "selection") && key.MatchString(r.scope) && key.MatchString(r.after) && key.MatchString(r.selection)
	case "monitor.subscribe":
		r.after = p.str("after")
		valid = p.has("worktree_id", "after") && key.MatchString(r.scope) && key.MatchString(r.after)
	case "monitor.unsubscribe":
		r.sub = p.str("subscription_id")
		valid = p.has("worktree_id", "subscription_id") && key.MatchString(r.scope) && key.MatchString(r.sub)
	case "monitor.report":
		w := decode(p["window"])
		r.window = Window{Start: w.str("start"), End: w.str("end"), TimeZone: w.str("time_zone")}
		r.asOf, _ = offline.Timestamp(p.str("as_of"))
		valid = p.has("worktree_id", "window", "as_of") && key.MatchString(r.scope) &&
			w.has("start", "end", "time_zone") && !r.asOf.IsZero()
	default:
		r.issue = unknownMethod
		return r
	}
	if !valid {
		r.issue = invalidParams
	}
	return r
}

type reading struct {
	Plan     *plan.Details `json:"plan,omitempty"`
	Omission string        `json:"plan_omitted,omitempty"`
	Kind     string        `json:"kind"`
	ID       string        `json:"worktree_id"`
	Snapshot
	Window *Window `json:"window,omitempty"`
}

func send(conn net.Conn, body map[string]any) error {
	body["jsonrpc"] = "2.0"
	wire, err := json.Marshal(body)
	if result, ok := body["result"].(reading); ok && result.Plan != nil && len(wire) > protocol.MaxBody {
		result.Plan = result.Plan.Compact()
		body["result"] = result
		wire, err = json.Marshal(body)
		if len(wire) > protocol.MaxBody && result.Plan.Measurements != nil {
			result.Plan.Measurements = &plan.Measurements{Issue: "size"}
			body["result"] = result
			wire, err = json.Marshal(body)
		}
		if len(wire) > protocol.MaxBody {
			result.Plan = nil
			result.Omission = "size"
			body["result"] = result
			wire, err = json.Marshal(body)
		}
	}
	if err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(rpcTimeout)); err != nil {
		return err
	}
	return protocol.WriteFrame(conn, wire)
}
