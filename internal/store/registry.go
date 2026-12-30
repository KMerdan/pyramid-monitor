// Package store manages explicit local project grants and their SQLite histories.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

var (
	ErrScope  = errors.New("worktree registration denied or no longer current")
	ErrAccess = errors.New("worktree cannot be inspected, check its permissions")
	// ErrUnsure neither confirms nor refutes the registered checkout. Its Git
	// repository is damaged or was out of reach just before, or Git cannot
	// run or does not answer. It keeps the grant like ErrAccess.
	ErrUnsure = errors.New("worktree cannot be verified, Git does not confirm it or cannot run")
	ErrState  = errors.New("unsafe, missing or incompatible monitor state")
	ErrActive = errors.New("revoke the registration before deleting it")
	ErrCursor = errors.New("stale or conflicting cursor")
	ErrBatch  = errors.New("invalid or oversized batch")
)

type Store struct {
	dir     *os.File
	catalog *sql.DB
	mu      sync.Mutex // serializes local administration, never ingestion
	live    map[string]*Registration
}

type Registration struct {
	store   *Store
	id      string
	project Project
	stamp   string
	done    chan struct{}
	denials atomic.Uint64

	mu   sync.Mutex // one writer and one publication order for this database
	db   *sql.DB
	subs map[*Subscription]chan struct{}
}

// Open requires an existing, dedicated private directory. The directory lock
// gives one local service exclusive ownership of revocation and notifications.
func Open(ctx context.Context, stateDir string) (*Store, error) {
	path, err := canonicalDir(stateDir)
	if err != nil || outsideGit(path) != nil {
		return nil, ErrState
	}
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := dir.Stat()
	if err != nil || !private(info) || unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		dir.Close()
		return nil, ErrState
	}
	file := filepath.Join(path, "registry.sqlite")
	_, err = os.Lstat(file)
	db, err := openDB(ctx, file, "", errors.Is(err, os.ErrNotExist))
	if err != nil {
		dir.Close()
		return nil, err
	}
	return &Store{dir: dir, catalog: db, live: make(map[string]*Registration)}, nil
}

func token() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *Store) path(id string) string {
	return filepath.Join(s.dir.Name(), id+".sqlite")
}

// Recheck the locked directory before opening or removing files by path.
func (s *Store) stateCurrent() bool {
	pinned, err := s.dir.Stat()
	if err != nil || !private(pinned) {
		return false
	}
	current, err := os.Lstat(s.dir.Name())
	return err == nil && os.SameFile(current, pinned) && outsideGit(s.dir.Name()) == nil
}

// Register is the only enrollment operation. Repeating an unchanged grant is
// idempotent. Reusing its path or moving its root retires the old grant.
func (s *Store) Register(ctx context.Context, p Project) (*Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live == nil {
		return nil, ErrScope
	}
	root, err := canonicalDir(p.Root)
	if err != nil {
		return nil, ErrScope
	}
	p.Root = root
	current, err := identify(ctx, p, s.dir.Name())
	if err != nil {
		return nil, err
	}
	rows, err := s.catalog.QueryContext(ctx, `
		SELECT id,root,metadata,plain,stamp FROM grants
		WHERE active AND (root=? OR anchor=?)`, root, current.anchor)
	if err != nil {
		return nil, err
	}
	var same string
	var stale []string
	for rows.Next() {
		var id, stamp string
		var prior Project
		if err := rows.Scan(&id, &prior.Root, &prior.Metadata, &prior.Plain, &stamp); err != nil {
			rows.Close()
			return nil, err
		}
		if !validID(id) {
			rows.Close()
			return nil, ErrState
		}
		retired, err := s.pendingRetirement(id)
		if err != nil {
			rows.Close()
			return nil, err
		}
		if prior == p && current.stamp == stamp && !retired {
			same = id
		} else {
			stale = append(stale, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range stale {
		if err := s.revoke(ctx, id); err != nil {
			return nil, err
		}
	}
	if same != "" {
		return s.attach(ctx, same, p, current.stamp, false)
	}

	id := token()
	r, err := s.attach(ctx, id, p, current.stamp, true)
	if err != nil {
		return nil, err
	}
	if _, err := s.catalog.ExecContext(ctx, "INSERT INTO grants VALUES(?,?,?,?,?,?,1)",
		id, p.Root, p.Metadata, p.Plain, current.anchor, current.stamp); err != nil {
		delete(s.live, id)
		return nil, errors.Join(err, r.stop(), removeFiles(s.path(id)))
	}
	return r, nil
}

// Resume reopens an existing grant for a caller's independently verified root.
// A client-supplied ID alone is never sufficient.
func (s *Store) Resume(ctx context.Context, id, root string) (*Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live == nil || !validID(id) || !filepath.IsAbs(root) {
		return nil, ErrScope
	}
	var p Project
	var stamp string
	err := s.catalog.QueryRowContext(ctx, `
		SELECT root,metadata,plain,stamp FROM grants WHERE active AND id=?`, id).
		Scan(&p.Root, &p.Metadata, &p.Plain, &stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrScope
	}
	if err != nil {
		return nil, err
	}
	if retired, err := s.pendingRetirement(id); err != nil {
		return nil, err
	} else if retired {
		return nil, errors.Join(ErrScope, s.revoke(ctx, id))
	}
	if path, err := canonicalDir(root); err != nil || path != p.Root {
		// A different path cannot authorize a grant or by itself revoke one.
		// Verify the recorded checkout even for a cold grant after restart.
		current, err := identify(ctx, p, s.dir.Name())
		if errors.Is(err, ErrScope) || (err == nil && current.stamp != stamp) {
			return nil, errors.Join(ErrScope, s.revoke(context.Background(), id))
		}
		return nil, errors.Join(ErrScope, err)
	}
	return s.attach(ctx, id, p, stamp, false)
}

func (s *Store) attach(ctx context.Context, id string, p Project, stamp string, create bool) (*Registration, error) {
	if !validID(id) || !s.stateCurrent() {
		return nil, ErrState
	}
	if r := s.live[id]; r != nil {
		if create {
			return nil, ErrState
		}
		if err := r.Check(ctx); err != nil {
			return nil, err
		}
		return r, nil
	}
	r := &Registration{
		store: s, id: id, project: p, stamp: stamp, done: make(chan struct{}),
		subs: make(map[*Subscription]chan struct{}),
	}
	if !create {
		if err := r.Check(ctx); err != nil {
			return nil, err
		}
	}
	db, err := openDB(ctx, s.path(id), id, create)
	if err != nil {
		return nil, err
	}
	r.db = db
	s.live[id] = r
	return r, nil
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (r *Registration) ID() string            { return r.id }
func (r *Registration) Metadata() string      { return r.project.Metadata }
func (r *Registration) Root() string          { return r.project.Root }
func (r *Registration) Done() <-chan struct{} { return r.done }

// Check before collecting from the source. Collectors must stop on Done and
// discard outstanding results. Commit independently verifies the grant again.
// ErrAccess and ErrUnsure deny this use without ending the grant. The next
// check compares the full identity again.
func (r *Registration) Check(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.check(ctx)
}

// Readable is Check for everything that shows what the metadata directory
// holds. It lists and enters that directory and each one directly in it, but
// opens no file and looks no deeper. A denial there also keeps the grant.
func (r *Registration) Readable(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil || r.project.Metadata == "" {
		return err
	}
	err := enter(filepath.Join(r.project.Root, r.project.Metadata), true)
	if err == nil || gone(err) {
		return nil // the next check tells about a replacement
	}
	r.denials.Add(1)
	return refusal(err)
}

// Denials grows whenever Check or Readable gives ErrAccess or ErrUnsure and
// with each Deny. Whatever was read before the latest one does not hold after
// it, since a failed check can stem from a denial that is over by now.
func (r *Registration) Denials() uint64 { return r.denials.Load() }

// Deny reports a denial that a reader met deeper in the project.
func (r *Registration) Deny() { r.denials.Add(1) }

func (r *Registration) check(ctx context.Context) error {
	select {
	case <-r.done:
		return ErrScope
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !r.store.stateCurrent() {
		return ErrState
	}
	// Finish what has begun even if the caller leaves meanwhile. Git may be
	// about to fail for want of a permission, and nobody else would know.
	current, err := identify(context.WithoutCancel(ctx), r.project, r.store.dir.Name())
	// The part that could be inspected may be enough to tell a replacement.
	same := current.stamp == "" || strings.HasPrefix(r.stamp+"/", current.stamp+"/")
	if err != nil && !errors.Is(err, ErrScope) && same {
		r.denials.Add(1)
		return err
	}
	if err != nil || current.stamp != r.stamp {
		// A detected replacement must not spring back to life at A → B → A.
		return errors.Join(ErrScope, r.store.disable(context.Background(), r.id), r.stop())
	}
	return ctx.Err()
}

// A synced marker denies access independently of the catalog writer. If the
// catalog is busy or the process stops mid-retirement, the next operation
// on this ID retries the update before any use of the original grant.
func (s *Store) pendingRetirement(id string) (bool, error) {
	_, err := os.Lstat(s.path(id) + ".retired")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, ErrState // not a reason to end a grant
	}
	return true, nil
}

func (s *Store) markRetired(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close(), s.dir.Sync())
}

func (s *Store) disable(ctx context.Context, id string) error {
	if !validID(id) || !s.stateCurrent() {
		return ErrState
	}
	path := s.path(id) + ".retired"
	markerErr := s.markRetired(path)
	result, err := s.catalog.ExecContext(ctx, "UPDATE grants SET active=0 WHERE id=?", id)
	if err != nil {
		return errors.Join(err, markerErr)
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return errors.Join(ErrScope, err, markerErr)
	}
	// The durable SQLite denial now supersedes the pending marker.
	if markerErr == nil {
		return os.Remove(path)
	}
	return nil
}

// Revoke persists the denial independently of a potentially busy event database.
func (s *Store) Revoke(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live == nil || !validID(id) {
		return ErrScope
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.live[id] == nil {
		var exists bool
		if err := s.catalog.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM grants WHERE id=?)", id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrScope
		}
	}
	return s.revoke(ctx, id)
}

func (s *Store) revoke(ctx context.Context, id string) error {
	r := s.live[id]
	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	err := s.disable(ctx, id)
	if r != nil {
		if err == nil {
			delete(s.live, id)
		}
		return errors.Join(err, r.stop())
	}
	return err
}

func (r *Registration) stop() error {
	select {
	case <-r.done:
		return nil
	default:
		close(r.done)
	}
	for sub := range r.subs {
		sub.close()
	}
	if r.db != nil {
		return r.db.Close()
	}
	return nil
}

// Delete removes one revoked grant's files, then its catalog row. An interrupted
// deletion can be retried while the grant remains disabled.
func (s *Store) Delete(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live == nil || !validID(id) {
		return ErrScope
	}
	var active bool
	err := s.catalog.QueryRowContext(ctx, "SELECT active FROM grants WHERE id=?", id).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrScope
	}
	if err != nil {
		return err
	}
	if active {
		if retired, err := s.pendingRetirement(id); err != nil {
			return err
		} else if !retired {
			return ErrActive
		}
		if err := s.revoke(ctx, id); err != nil {
			return err
		}
	}
	if !s.stateCurrent() {
		return ErrState
	}
	if err := removeFiles(s.path(id)); err != nil {
		return err
	}
	delete(s.live, id)
	_, err = s.catalog.ExecContext(ctx, "DELETE FROM grants WHERE id=? AND NOT active", id)
	return err
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live == nil {
		return nil
	}
	var err error
	for _, r := range s.live {
		r.mu.Lock()
		err = errors.Join(err, r.stop())
		r.mu.Unlock()
	}
	s.live = nil
	return errors.Join(err, s.catalog.Close(), s.dir.Close())
}
