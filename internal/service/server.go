package service

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/store"
)

const maxClients = 64

type grant struct {
	reg     *store.Registration
	route   route
	clients map[*net.UnixConn]struct{}
}

type Server struct {
	dir       string
	registry  *store.Store
	source    Source
	admin     sync.Mutex
	mu        sync.Mutex // never held while reading a source or writing to a client
	grants    map[string]*grant
	every     time.Duration // between checks of idle grants
	ctx       context.Context
	fail      context.CancelCauseFunc
	pinned    os.FileInfo
	published []byte
	workers   sync.WaitGroup
}

// New constructs a single-use server with no allowed worktrees. Registration
// is an administrative Go operation. A socket peer cannot enroll a root.
func New(home string, registry *store.Store, source Source) *Server {
	return &Server{dir: filepath.Join(home, directory), registry: registry, source: source, grants: make(map[string]*grant), every: 10 * time.Second}
}

// Register admits only a live handle from the locked store. Neither an
// earlier grant on disk nor the discovery file confers live access.
func (s *Server) Register(ctx context.Context, r *store.Registration) error {
	s.admin.Lock()
	defer s.admin.Unlock()
	if r == nil {
		return store.ErrScope
	}
	entry, err := routeFor(r)
	if err != nil {
		return err
	}
	current, err := s.registry.Resume(ctx, r.ID(), r.Root())
	if err != nil || current != r {
		return store.ErrScope
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx != nil && s.ctx.Err() != nil {
		return store.ErrState
	}
	for _, g := range s.grants {
		select {
		case <-g.reg.Done():
			s.retire(g)
		default:
			if g.reg == r {
				return nil
			}
			if g.route.Root == entry.Root {
				return store.ErrScope
			}
		}
	}
	g := &grant{reg: r, route: entry, clients: make(map[*net.UnixConn]struct{})}
	s.grants[r.ID()] = g
	if s.ctx != nil {
		if err := s.publish(); err != nil {
			delete(s.grants, r.ID())
			return err
		}
		s.watch(g)
	}
	return nil
}

// Revoke stops delivery before removing the route and persisting the denial.
// No pending result or unread hint can be sent after this operation returns.
func (s *Server) Revoke(ctx context.Context, id string) error {
	s.admin.Lock()
	defer s.admin.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	g := s.grants[id]
	if g == nil {
		s.mu.Unlock()
		return store.ErrScope
	}
	s.retire(g)
	var err error
	if s.ctx != nil {
		err = s.publish()
		if err != nil {
			s.fail(err)
		}
	}
	s.mu.Unlock()
	return errors.Join(err, s.registry.Revoke(context.Background(), id))
}

func (s *Server) retire(g *grant) {
	delete(s.grants, g.reg.ID())
	g.disconnect()
}

func (g *grant) disconnect() {
	for conn := range g.clients {
		conn.Close()
	}
}

// Observe retirement by store users such as a source collector as well as
// by the service. Idle subscriptions also lose access on checkout replacement.
func (s *Server) watch(g *grant) {
	s.workers.Go(func() {
		tick := time.NewTicker(s.every)
		defer tick.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-tick.C:
				err := g.reg.Check(s.ctx)
				if err == nil {
					continue
				}
				if !errors.Is(err, store.ErrScope) && !errors.Is(err, store.ErrState) {
					// Not verifiable now. Keep the route, since every request
					// checks again, but leave no idle subscription behind.
					s.mu.Lock()
					g.disconnect()
					s.mu.Unlock()
					continue
				}
			case <-g.reg.Done():
			}
			s.mu.Lock()
			if s.grants[g.reg.ID()] == g && s.ctx.Err() == nil {
				s.retire(g)
				if err := s.publish(); err != nil {
					s.fail(err)
				}
			}
			s.mu.Unlock()
			return
		}
	})
}

func (s *Server) authorize(ctx context.Context, conn *net.UnixConn, id string, prior *grant) (*grant, error) {
	if !sameUser(conn) {
		return nil, store.ErrScope
	}
	s.mu.Lock()
	g := s.grants[id]
	s.mu.Unlock()
	if g == nil || prior != nil && prior != g {
		return nil, store.ErrScope
	}
	if err := g.reg.Readable(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.grants[id] != g || !s.intact() {
		return nil, store.ErrScope
	}
	select {
	case <-g.reg.Done():
		return nil, store.ErrScope
	default:
		g.clients[conn] = struct{}{}
		return g, nil
	}
}

// Serve binds only the private Unix socket. Cancelling ctx interrupts idle
// reads and blocked writes, waits for all readers and watches, and clears
// discovery. The caller retains ownership of the source and registry.
func (s *Server) Serve(ctx context.Context) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	s.mu.Lock()
	info, err := privateDir(s.dir)
	if err != nil || s.ctx != nil || s.registry == nil || s.source == nil {
		s.mu.Unlock()
		return store.ErrState
	}
	s.ctx, s.fail, s.pinned = ctx, cancel, info
	ln, cleanup, err := listen(s.dir)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	defer cleanup()
	if err := s.publish(); err != nil {
		s.mu.Unlock()
		return err
	}
	for _, g := range s.grants {
		s.watch(g)
	}
	s.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()

	slots := make(chan struct{}, maxClients)
	for {
		conn, acceptErr := ln.AcceptUnix()
		if acceptErr != nil {
			if ctx.Err() == nil {
				err = acceptErr
			}
			break
		}
		if !sameUser(conn) {
			conn.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
			s.workers.Go(func() {
				defer func() { <-slots }()
				s.serveConn(ctx, conn)
			})
		default:
			conn.Close()
		}
	}
	if errors.Is(context.Cause(ctx), store.ErrState) {
		err = store.ErrState
	}
	cancel(nil)
	s.mu.Lock()
	clear(s.grants)
	err = errors.Join(err, s.publish())
	s.mu.Unlock()
	s.workers.Wait()
	return err
}
