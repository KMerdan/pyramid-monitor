package service

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/KMerdan/pyramid-monitor/protocol"
)

const queueSize = 8

type call struct {
	request
	ctx       context.Context
	cancel    context.CancelFunc
	duplicate bool // guarded by pendingMu
}

type session struct {
	server    *Server
	conn      *net.UnixConn
	queue     chan *call
	pendingMu sync.Mutex
	pending   map[string]*call

	// Owned by the one dispatch/writer goroutine.
	minor   uint16
	hello   bool
	grant   *grant
	denials uint64 // of that grant, before the source was asked
	sub     string
	changes <-chan struct{}
	stop    func()
}

func (s *Server) serveConn(ctx context.Context, conn *net.UnixConn) {
	ctx, cancel := context.WithCancel(ctx)
	c := &session{server: s, conn: conn, queue: make(chan *call, queueSize), pending: make(map[string]*call)}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	go func() {
		defer close(done)
		defer cancel()
		// Stop delivery before cancellation releases any blocked source.
		defer conn.Close()
		c.read(ctx)
	}()
	defer func() {
		cancel()
		stop()
		conn.Close()
		<-done
		c.unsubscribe()
		if c.grant != nil {
			s.mu.Lock()
			delete(c.grant.clients, conn)
			s.mu.Unlock()
		}
	}()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case req := <-c.queue:
			if !c.dispatch(req) {
				return
			}
		case _, ok := <-c.changes:
			if !c.notify(ctx, ok) {
				return
			}
		}
	}
}

// Keep reading cancellation notifications and EOF while a source is busy.
// Queue only validated fields, never raw frames. A full request queue closes
// this connection. Source hints have their own single coalescing slot.
func (c *session) read(ctx context.Context) {
	reader := bufio.NewReader(c.conn)
	c.conn.SetReadDeadline(time.Now().Add(rpcTimeout))
	for {
		if _, err := reader.Peek(1); err != nil {
			return
		}
		c.conn.SetReadDeadline(time.Now().Add(rpcTimeout))
		raw, err := protocol.ReadFrame(reader)
		c.conn.SetReadDeadline(time.Time{})
		var r request
		switch {
		case errors.Is(err, protocol.ErrMessage):
			r.issue = parseError
		case err != nil:
			return
		default:
			r = parse(raw)
		}
		c.pendingMu.Lock()
		if r.target != "" {
			if pending := c.pending[r.target]; pending != nil {
				pending.cancel()
			}
			c.pendingMu.Unlock()
			continue
		}
		if pending := c.pending[r.id]; pending != nil {
			pending.duplicate = true
			pending.cancel()
			c.pendingMu.Unlock()
			continue
		}
		callCtx, cancel := context.WithCancel(ctx)
		req := &call{request: r, ctx: callCtx, cancel: cancel}
		if r.id != "" {
			c.pending[r.id] = req
		}
		c.pendingMu.Unlock()
		select {
		case c.queue <- req:
		default:
			cancel()
			return
		}
	}
}

func (c *session) dispatch(req *call) bool {
	defer req.cancel()
	ctx, cancel := context.WithTimeout(req.ctx, rpcTimeout)
	defer cancel()
	result, issue := c.handle(ctx, req.request)
	if issue == nil && req.scope != "" {
		// The grant or checkout may have changed while the request was in flight.
		if err := c.check(ctx, req.scope); err != nil {
			issue = failure(err)
		} else if _, ok := result.(reading); (ok || req.method == "monitor.inspect") && c.denials != c.grant.reg.Denials() {
			issue = unavailable // another client may already know
		}
	}
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	delete(c.pending, req.id)
	if req.duplicate {
		issue = duplicateID
	}
	reply := map[string]any{"id": req.id}
	if req.id == "" {
		reply["id"] = nil
	}
	if issue != nil {
		if req.method == "monitor.subscribe" && result != nil {
			c.unsubscribe()
		}
		reply["error"] = issue
	} else {
		reply["result"] = result
	}
	return send(c.conn, reply) == nil && issue != unsupportedVersion && issue != duplicateID && issue != denied
}

func (c *session) check(ctx context.Context, id string) error {
	g, err := c.server.authorize(ctx, c.conn, id, c.grant)
	if err == nil {
		c.grant = g
	}
	return err
}

func (c *session) handle(ctx context.Context, r request) (any, *fault) {
	if r.issue != nil {
		return nil, r.issue
	}
	if r.method == "monitor.hello" {
		if c.hello {
			return nil, invalidRequest
		}
		c.hello = true
		c.minor = r.minor
		caps := []string{"snapshot", "subscribe"}
		if c.minor >= 1 {
			caps = append(caps, "insights")
			if _, ok := c.server.source.(Inspector); ok {
				caps = append(caps, "plan_details", "inspect", "measurements")
			}
		}
		if _, ok := c.server.source.(Reporter); ok {
			caps = append(caps, "report")
		}
		return map[string]any{"kind": "hello", "major": 1, "minor": c.minor, "capabilities": append(caps, "cancel")}, nil
	}
	if !c.hello {
		return nil, invalidRequest
	}
	if err := c.check(ctx, r.scope); err != nil {
		return nil, failure(err)
	}
	src, reg := c.server.source, c.grant.reg
	if _, ok := src.(Inspector); r.details && (!ok || c.minor < 1) {
		return nil, invalidParams
	}
	c.denials = reg.Denials()
	switch r.method {
	case "monitor.inspect":
		provider, ok := src.(Inspector)
		if c.minor < 1 || !ok {
			return nil, unknownMethod
		}
		view, err := provider.Inspect(ctx, reg, r.after, r.selection)
		if err != nil {
			return nil, failure(err)
		}
		return map[string]any{"kind": "inspection", "worktree_id": r.scope, "cursor": r.after, "selection": r.selection, "view": view}, nil
	case "monitor.subscribe":
		if c.stop != nil {
			return nil, unavailable
		}
		changes, stop, err := src.Subscribe(ctx, reg, r.after)
		if err != nil {
			return nil, failure(err)
		}
		if changes == nil || stop == nil {
			if stop != nil {
				stop()
			}
			return nil, internalError
		}
		var token [16]byte
		rand.Read(token[:])
		c.sub, c.changes, c.stop = hex.EncodeToString(token[:]), changes, stop
		return map[string]any{"kind": "subscribed", "worktree_id": r.scope, "subscription_id": c.sub}, nil
	case "monitor.unsubscribe":
		if r.sub != c.sub {
			return nil, denied
		}
		c.unsubscribe()
		return map[string]any{"kind": "unsubscribed", "worktree_id": r.scope, "subscription_id": r.sub}, nil
	}
	out := reading{Kind: "snapshot", ID: r.scope}
	var err error
	if r.method == "monitor.report" {
		reporter, ok := src.(Reporter)
		if !ok {
			return nil, unknownMethod
		}
		if _, _, valid := r.window.Bounds(); !valid {
			return nil, invalidParams
		}
		out.Kind, out.Window = "report", &r.window
		out.Snapshot, err = reporter.Report(ctx, reg, r.asOf, r.window)
		if err == nil && !out.AsOf.Equal(r.asOf) {
			return nil, internalError
		}
	} else {
		out.Snapshot, err = src.Snapshot(ctx, reg)
	}
	if err != nil {
		return nil, failure(err)
	}
	// Never extend an older frame, a windowed report or a stale
	// publication with current recommendations.
	if c.minor == 0 || out.Kind != "snapshot" || out.Freshness != "current" {
		out.Insights = nil
	}
	if r.details && out.Insights != nil && out.Insights.Plan != "" {
		out.Plan = out.Panel
		if r.measurements && out.Plan != nil && out.Measurements != nil {
			panel := *out.Plan
			panel.Measurements = out.Measurements
			out.Plan = &panel
		}
		if out.Plan == nil {
			out.Omission = "unavailable"
		}
	}
	out.AsOf = out.AsOf.UTC()
	if !out.valid() {
		return nil, internalError
	}
	return out, nil
}

func (c *session) unsubscribe() {
	if c.stop != nil {
		c.stop()
		c.sub, c.changes, c.stop = "", nil, nil
	}
}

func (c *session) notify(ctx context.Context, changed bool) bool {
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	reg := c.grant.reg
	if c.check(ctx, reg.ID()) != nil {
		return false
	}
	params := map[string]any{"worktree_id": reg.ID(), "subscription_id": c.sub}
	if changed {
		view, err := c.server.source.Snapshot(ctx, reg)
		if c.check(ctx, reg.ID()) != nil {
			return false
		}
		if err == nil && view.valid() {
			params["cursor"] = view.Cursor
			return send(c.conn, map[string]any{"method": "monitor.changed", "params": params}) == nil
		}
	}
	c.unsubscribe()
	params["reason"] = "reset"
	return send(c.conn, map[string]any{"method": "monitor.resync", "params": params}) == nil
}
