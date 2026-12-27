package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
)

const (
	MaxRows  = 128
	MaxBytes = 1 << 20
)

// Batch advances one adapter's opaque position by compare-and-swap. The
// initial After is empty. Next must identify a new source position.
type Batch struct {
	Source, After, Next string
	Observations        []json.RawMessage
}

type Result struct {
	Added, Duplicates, Invalid, Conflicts int
	Replayed                              bool // exact retransmission of this source's last committed batch
}

type Snapshot struct {
	Cursor                     string // opaque publication cursor across all sources in this grant
	Events, Invalid, Conflicts int64
}

func (b Batch) prepare(id string) ([]event, []byte, error) {
	if len(b.Observations) > MaxRows || !keyPattern.MatchString(b.Source) ||
		!keyPattern.MatchString(b.Next) || (b.After != "" && !keyPattern.MatchString(b.After)) || b.After == b.Next {
		return nil, nil, ErrBatch
	}
	h := sha256.New()
	remaining := MaxBytes
	events := make([]event, len(b.Observations))
	h.Write([]byte(b.After))
	h.Write([]byte{0})
	for i, row := range b.Observations {
		if len(row) > remaining {
			return nil, nil, ErrBatch
		}
		remaining -= len(row)
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(row))))
		h.Write(row)
		events[i], _ = decode(row, id, b.Source)
	}
	return events, h.Sum(nil), nil
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func position(ctx context.Context, db queryer, source string) (string, []byte, error) {
	var cursor string
	var receipt []byte
	err := db.QueryRowContext(ctx, "SELECT position,receipt FROM positions WHERE source=?", source).Scan(&cursor, &receipt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	return cursor, receipt, err
}

func (r *Registration) Position(ctx context.Context, source string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return "", err
	}
	if !keyPattern.MatchString(source) {
		return "", ErrBatch
	}
	cursor, _, err := position(ctx, r.db, source)
	return cursor, err
}

// Commit validates outside the write transaction. Each invalid or conflicting
// row contributes only to a rejection count. The first accepted event wins.
func (r *Registration) Commit(ctx context.Context, batch Batch) (Result, error) {
	return r.commit(ctx, batch, false)
}

// CommitClean requires the whole page to match the durable history. A live
// collector must not cache a cursor for rejected or conflicting evidence.
func (r *Registration) CommitClean(ctx context.Context, batch Batch) (Result, error) {
	return r.commit(ctx, batch, true)
}

func (r *Registration) commit(ctx context.Context, batch Batch, strict bool) (Result, error) {
	events, receipt, err := batch.prepare(r.id)
	if err != nil {
		return Result{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, transactionLimit)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	current, last, err := position(ctx, tx, batch.Source)
	if err != nil {
		return Result{}, err
	}
	if current == batch.Next && bytes.Equal(receipt, last) {
		return Result{Replayed: true}, nil
	}
	if current != batch.After {
		return Result{}, ErrCursor
	}
	var result Result
	for _, e := range events {
		if err := result.add(ctx, tx, batch.Source, e); err != nil {
			return Result{}, err
		}
	}
	if strict && result.Invalid+result.Conflicts > 0 {
		return Result{}, ErrBatch
	}
	if _, err := tx.ExecContext(ctx, `
        UPDATE state SET cursor=?,events=events+?,invalid=invalid+?,conflicts=conflicts+?`,
		token(), result.Added, result.Invalid, result.Conflicts); err != nil {
		return Result{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO positions VALUES(?,?,?) ON CONFLICT(source)
		DO UPDATE SET position=excluded.position,receipt=excluded.receipt`,
		batch.Source, batch.Next, receipt); err != nil {
		return Result{}, err
	}
	if err := r.check(ctx); err != nil {
		return Result{}, err
	}
	if err := tx.Commit(); err != nil {
		return Result{}, err
	}
	for _, changed := range r.subs {
		select {
		case changed <- struct{}{}:
		default: // one pending invalidation covers all later publications
		}
	}
	return result, nil
}

func (result *Result) add(ctx context.Context, tx *sql.Tx, source string, e event) error {
	if e.id == "" {
		result.Invalid++
		return nil
	}
	var prior []byte
	err := tx.QueryRowContext(ctx, "SELECT immutable FROM history WHERE source=? AND event_id=?", source, e.id).Scan(&prior)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err := tx.ExecContext(ctx, "INSERT INTO history(source,event_id,immutable,body) VALUES(?,?,?,?)",
			source, e.id, e.immutable[:], e.body)
		result.Added++
		return err
	case err != nil:
		return err
	case bytes.Equal(prior, e.immutable[:]):
		result.Duplicates++
	default:
		result.Conflicts++
	}
	return nil
}

func (r *Registration) Snapshot(ctx context.Context) (Snapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return Snapshot{}, err
	}
	var s Snapshot
	err := r.db.QueryRowContext(ctx, "SELECT cursor,events,invalid,conflicts FROM state").
		Scan(&s.Cursor, &s.Events, &s.Invalid, &s.Conflicts)
	return s, err
}

type Record struct {
	Sequence int64
	Body     json.RawMessage
}

// History pages through original accepted evidence in commit order.
func (r *Registration) History(ctx context.Context, after int64, limit int) ([]Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	if after < 0 || limit < 1 || limit > MaxRows {
		return nil, ErrBatch
	}
	rows, err := r.db.QueryContext(ctx, "SELECT seq,body FROM history WHERE seq>? ORDER BY seq LIMIT ?", after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []Record
	for rows.Next() {
		var rec Record
		if err := rows.Scan(&rec.Sequence, &rec.Body); err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, rows.Err()
}

// Subscription coalesces change hints. Closing Changed retires the handle.
type Subscription struct {
	Changed <-chan struct{}
	r       *Registration
}

// Subscribe checks the snapshot cursor and attaches under the writer lock.
// ErrCursor instructs a client to resnapshot before subscribing again.
func (r *Registration) Subscribe(ctx context.Context, after string) (*Subscription, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	var cursor string
	if err := r.db.QueryRowContext(ctx, "SELECT cursor FROM state").Scan(&cursor); err != nil {
		return nil, err
	}
	if after != cursor {
		return nil, ErrCursor
	}
	ch := make(chan struct{}, 1)
	sub := &Subscription{Changed: ch, r: r}
	r.subs[sub] = ch
	return sub, nil
}

func (sub *Subscription) Close() {
	sub.r.mu.Lock()
	defer sub.r.mu.Unlock()
	sub.close()
}

func (sub *Subscription) close() {
	if ch, ok := sub.r.subs[sub]; ok {
		delete(sub.r.subs, sub)
		select {
		case <-ch:
		default:
		}
		close(ch)
	}
}
