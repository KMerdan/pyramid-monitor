package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

const catalogSQL = `
CREATE TABLE grants (
    id TEXT PRIMARY KEY,
    root TEXT NOT NULL,
    metadata TEXT NOT NULL,
    plain INTEGER NOT NULL,
    anchor TEXT NOT NULL,
    stamp TEXT NOT NULL,
    active INTEGER NOT NULL CHECK (active IN (0,1))
) STRICT;
CREATE UNIQUE INDEX granted_root ON grants(root) WHERE active;
CREATE UNIQUE INDEX granted_anchor ON grants(anchor) WHERE active;
PRAGMA application_id = 1347240769;
PRAGMA user_version = 1;`

const observationsV1 = `
CREATE TABLE state (
    binding TEXT PRIMARY KEY,
    cursor TEXT NOT NULL,
    events INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE TABLE positions (
    source TEXT PRIMARY KEY,
    position TEXT NOT NULL,
    receipt BLOB NOT NULL
) STRICT;
CREATE TABLE history (
    seq INTEGER PRIMARY KEY,
    source TEXT NOT NULL,
    event_id TEXT NOT NULL,
    immutable BLOB NOT NULL,
    body BLOB NOT NULL,
    UNIQUE (source, event_id)
) STRICT;
PRAGMA application_id = 1347240770;
PRAGMA user_version = 1;`

const observationsV2 = `
ALTER TABLE state ADD COLUMN invalid INTEGER NOT NULL DEFAULT 0;
ALTER TABLE state ADD COLUMN conflicts INTEGER NOT NULL DEFAULT 0;
PRAGMA user_version = 2;`

const transactionLimit = 2 * time.Second

var suffixes = []string{"-journal", "-wal", "-shm", ".retired", ""}

func removeFiles(path string) error {
	for _, suffix := range suffixes {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func private(info os.FileInfo) bool {
	return info.Mode().Perm()&0077 == 0 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

// Never follow an existing database or sidecar into a project. Use mode=rw
// on every connection so a missing database cannot silently reset a cursor.
func openDB(ctx context.Context, path, binding string, create bool) (*sql.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, suffix := range suffixes {
		info, err := os.Lstat(path + suffix)
		if errors.Is(err, os.ErrNotExist) && (create || suffix != "") {
			continue
		}
		if err != nil || create || !info.Mode().IsRegular() || !private(info) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return nil, ErrState
		}
	}
	if create {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_txlock=immediate&_pragma=busy_timeout(100)&_pragma=synchronous(FULL)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(ctx, transactionLimit)
	defer cancel()
	if err := migrate(ctx, db, binding, create); err != nil {
		err = errors.Join(err, db.Close())
		if create {
			err = errors.Join(err, removeFiles(path))
		}
		return nil, err
	}
	return db, nil
}

func migrate(ctx context.Context, db *sql.DB, binding string, create bool) error {
	var app, version int
	if err := db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); err != nil {
		return err
	}
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if !create {
		if binding == "" {
			if app != 1347240769 || version != 1 {
				return ErrState
			}
		} else {
			if app != 1347240770 || version < 1 || version > 2 {
				return ErrState
			}
			var owner string
			var n int
			if err := db.QueryRowContext(ctx, "SELECT count(*),min(binding) FROM state").Scan(&n, &owner); err != nil {
				return errors.Join(ErrState, err)
			}
			if n != 1 || owner != binding {
				return ErrState
			}
		}
	}
	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		return err
	}
	if journal != "wal" {
		return ErrState
	}
	if !create && (binding == "" || version == 2) {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if binding == "" {
		_, err = tx.ExecContext(ctx, catalogSQL)
	} else {
		if create {
			if _, err = tx.ExecContext(ctx, observationsV1); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO state(binding,cursor) VALUES(?,?)", binding, token()); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, observationsV2)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
