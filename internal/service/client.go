package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/offline"
	"github.com/KMerdan/pyramid-monitor/protocol"
)

// Consume reads one snapshot or follows one binding until cancelled. It
// never consults desktop discovery. Only a delivered cursor is resumable.
func Consume(ctx context.Context, home, id string, watch bool, out io.Writer) error {
	if !key.MatchString(id) {
		return denied
	}
	var cursor string
	delay := 100 * time.Millisecond
	for {
		err := consume(ctx, home, id, watch, &cursor, out)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !watch || cursor == "" || err != unavailable {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
			delay = min(4*time.Second, 2*delay)
		}
	}
}

type client struct {
	conn       *net.UnixConn
	scope, sub string
	seq        int
	dirty      bool
}

func withClient(ctx context.Context, home, id string, required []string, use func(*client) error) error {
	dir := filepath.Join(home, directory)
	if _, err := privateDir(dir); err != nil {
		return unavailable
	}
	path := filepath.Join(dir, socketName)
	if _, err := safeSocket(path); err != nil {
		return unavailable
	}
	dialer := net.Dialer{Timeout: rpcTimeout}
	stream, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return unavailable
	}
	defer stream.Close()
	stop := context.AfterFunc(ctx, func() { stream.Close() })
	defer stop()
	c := client{conn: stream.(*net.UnixConn), scope: id}
	if !sameUser(c.conn) {
		return denied
	}
	hello, err := c.call("hello", "hello", map[string]any{"major": 1, "minor": 0})
	if err != nil {
		return err
	}
	var caps []string
	if !hello.has("kind", "major", "minor", "capabilities") || string(hello["major"]) != "1" || string(hello["minor"]) != "0" ||
		json.Unmarshal(hello["capabilities"], &caps) != nil || len(caps) > 64 {
		return unsupportedVersion
	}
	for i, name := range caps {
		if !key.MatchString(name) || slices.Contains(caps[:i], name) {
			return invalidRequest
		}
	}
	for _, name := range required {
		if !slices.Contains(caps, name) {
			return unsupportedVersion
		}
	}
	return use(&c)
}

func consume(ctx context.Context, home, id string, watch bool, cursor *string, out io.Writer) error {
	required := []string{"snapshot"}
	if watch {
		required = append(required, "subscribe")
	}
	return withClient(ctx, home, id, required, func(c *client) error {
		return c.stream(watch, cursor, out)
	})
}

func (c *client) stream(watch bool, cursor *string, out io.Writer) error {
	if *cursor != "" {
		if err := c.subscribe(*cursor); err != nil && err != expired {
			return err
		}
	}
	for {
		c.dirty = false
		body, err := c.call("snapshot", "snapshot", map[string]any{"worktree_id": c.scope})
		if err != nil {
			return err
		}
		var view reading
		encoded, _ := json.Marshal(body)
		_, stampErr := offline.Timestamp(body.str("as_of"))
		if !body.has("kind", "worktree_id", "as_of", "cursor", "metrics", "freshness") || stampErr != nil ||
			json.Unmarshal(encoded, &view) != nil || !view.valid() || !metricFields(body["metrics"]) {
			return invalidRequest
		}
		if c.dirty {
			continue
		}
		if watch && c.sub == "" {
			if err := c.subscribe(view.Cursor); err == expired {
				continue
			} else if err != nil {
				return err
			}
		}
		if *cursor != view.Cursor {
			if err := json.NewEncoder(out).Encode(view); err != nil {
				return err
			}
			*cursor = view.Cursor
		}
		if !watch {
			return nil
		}
		c.conn.SetReadDeadline(time.Time{})
		body, err = receive(c.conn)
		if err != nil {
			return err
		}
		if !c.notification(body) {
			return invalidRequest
		}
	}
}

func (c *client) subscribe(cursor string) error {
	result, err := c.call("subscribe", "subscribed", map[string]any{"worktree_id": c.scope, "after": cursor})
	if err != nil {
		return err
	}
	c.sub = result.str("subscription_id")
	if !result.has("kind", "worktree_id", "subscription_id") || !key.MatchString(c.sub) {
		return invalidRequest
	}
	return nil
}

func receive(conn net.Conn) (object, error) {
	raw, err := protocol.ReadFrame(conn)
	if errors.Is(err, protocol.ErrMessage) || errors.Is(err, protocol.ErrLength) {
		return nil, invalidRequest
	}
	if err != nil {
		return nil, unavailable
	}
	return decode(raw), nil
}

// Consume hints even while awaiting a response. If a hint invalidates the
// in-flight read, retry before emitting anything.
func (c *client) call(method, kind string, params map[string]any) (object, error) {
	c.seq++
	id := strconv.Itoa(c.seq)
	if send(c.conn, map[string]any{"method": "monitor." + method, "id": id, "params": params}) != nil {
		return nil, unavailable
	}
	c.conn.SetReadDeadline(time.Now().Add(rpcTimeout))
	for {
		reply, err := receive(c.conn)
		if err != nil {
			return nil, err
		}
		if c.notification(reply) {
			continue
		}
		if reply.str("jsonrpc") != "2.0" || reply.str("id") != id {
			return nil, invalidRequest
		}
		if reply.has("jsonrpc", "id", "error") {
			var f fault
			if !decode(reply["error"]).has("code", "message") || json.Unmarshal(reply["error"], &f) != nil {
				return nil, invalidRequest
			}
			for _, known := range []*fault{parseError, invalidRequest, unknownMethod, invalidParams, internalError, unsupportedVersion, denied, expired, cancelled, duplicateID, unavailable} {
				if *known == f {
					return nil, known
				}
			}
			return nil, invalidRequest
		}
		result := decode(reply["result"])
		if !reply.has("jsonrpc", "id", "result") || result.str("kind") != kind ||
			kind != "hello" && result.str("worktree_id") != c.scope {
			return nil, invalidRequest
		}
		if ext, ok := result["extensions"]; ok {
			flags := decode(ext)
			if flags == nil || len(flags) > 16 {
				return nil, invalidRequest
			}
			for name, value := range flags {
				if !key.MatchString(name) || string(value) != "true" && string(value) != "false" {
					return nil, invalidRequest
				}
			}
			delete(result, "extensions")
		}
		return result, nil
	}
}

func (c *client) notification(body object) bool {
	if c.sub == "" || !body.has("jsonrpc", "method", "params") || body.str("jsonrpc") != "2.0" {
		return false
	}
	p := decode(body["params"])
	if p.str("worktree_id") != c.scope || p.str("subscription_id") != c.sub {
		return false
	}
	switch body.str("method") {
	case "monitor.changed":
		if !p.has("worktree_id", "subscription_id", "cursor") || !key.MatchString(p.str("cursor")) {
			return false
		}
	case "monitor.resync":
		if !p.has("worktree_id", "subscription_id", "reason") || !slices.Contains([]string{"expired", "overflow", "reset"}, p.str("reason")) {
			return false
		}
		c.sub = ""
	default:
		return false
	}
	c.dirty = true
	return true
}

// Unavailable metrics must explicitly carry null. Go's default decoder
// would also accept a missing value or a case-insensitive field name.
func metricFields(raw json.RawMessage) bool {
	for _, value := range decode(raw) {
		m := decode(value)
		if m["state"] == nil || m["value"] == nil {
			return false
		}
		if m.str("state") == "known" {
			if len(m) != 2 {
				return false
			}
		} else if len(m) != 3 || m["reason"] == nil {
			return false
		}
	}
	return true
}
