// Package codex imports immutable, opt-in counter records. It never installs a
// hook, enumerates accounts, reads a transcript or assigns a workflow phase.
package codex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	maxRecord     = 4096
	maxEntries    = 16384
	timestamp     = "2006-01-02T15:04:05.000Z"
	requestSchema = "orca-codex-request-v1"
	turnSchema    = "orca-codex-usage-v1"
)

var (
	ErrScope  = errors.New("expected an authorized canonical worktree and private counter directory")
	ErrLimit  = errors.New("counter folder exceeds the bounded import size")
	hashRE    = regexp.MustCompile("^[0-9a-f]{64}$")
	bindingRE = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$")
)

// Scope must come from a previously authorized registration. Legacy explicitly
// opts the owner into the old shared ledger, which has no account provenance.
type Scope struct {
	WorktreeID  string
	Checkout    string
	AccountHome string
	Legacy      bool
}

// Record is private evidence for the attribution engine. All join keys are
// digests. A cumulative turn is a reconciliation signal, never another request.
type Record struct {
	ID, Turn, Request, Origin                          string
	At                                                 string
	Input, Output, CachedInput, ReasoningOutput, Total int64
}

type Report struct {
	Imported, Replayed, Invalid, Conflicts int
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func canonical(s string) bool {
	if !filepath.IsAbs(s) || filepath.Clean(s) != s {
		return false
	}
	resolved, err := filepath.EvalSymlinks(s)
	info, e := os.Stat(s)
	return err == nil && e == nil && info.IsDir() && resolved == s
}

func directoryKey(path string, account bool) (string, error) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", ErrScope
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || account && (int(st.Uid) != os.Getuid() || info.Mode().Perm()&0022 != 0) {
		return "", ErrScope
	}
	return digest(fmt.Sprintf("%d:%d:%s", st.Dev, st.Ino, path)), nil
}

// Location narrows watcher registration to this one authorized ledger.
// It never creates the directory or enumerates other roots.
func (s Scope) Location() (string, error) { return s.folder() }

func (s Scope) folder() (string, error) {
	if !canonical(s.Checkout) || !bindingRE.MatchString(s.WorktreeID) {
		return "", ErrScope
	}
	home, err := os.UserHomeDir()
	if err != nil || !canonical(home) {
		return "", ErrScope
	}
	var base string
	key := digest(s.Checkout)
	if s.Legacy {
		if s.AccountHome != "" {
			return "", ErrScope
		}
		base = filepath.Join(home, ".local/state/pyramid-task/orca-monitor-v1")
	} else {
		account := s.AccountHome
		if filepath.Base(account) != "home" ||
			filepath.Dir(filepath.Dir(account)) != filepath.Join(home, "Library/Application Support/orca/codex-accounts") ||
			!canonical(account) {
			return "", ErrScope
		}
		ak, err := directoryKey(account, true)
		if err != nil {
			return "", err
		}
		key, err = directoryKey(s.Checkout, false)
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local/state/pyramid-monitor/codex", ak)
	}
	folder := filepath.Join(base, key)
	if rel, e := filepath.Rel(s.Checkout, folder); e != nil || rel == "." || filepath.IsLocal(rel) {
		return "", ErrScope
	}
	return folder, nil
}

func private(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid() && info.Mode().Perm()&0077 == 0 &&
		(info.IsDir() || info.Mode().IsRegular() && stat.Nlink == 1 && info.Size() <= maxRecord)
}

// Decode the flat allowlist strictly. In particular, a missing or duplicated
// field, null, float, or inconsistent subset cannot become a measured zero.
func decode(name string, data []byte) (Record, bool) {
	var r Record
	stem, ok := strings.CutSuffix(name, ".json")
	if !ok || len(data) > maxRecord {
		return r, false
	}
	ids := strings.Split(stem, "-")
	if len(ids) != 2 && len(ids) != 3 {
		return r, false
	}
	for _, s := range ids {
		if !hashRE.MatchString(s) {
			return r, false
		}
	}
	r.Turn = ids[0]
	schema := turnSchema
	if len(ids) == 3 {
		r.Request = ids[1]
		schema = requestSchema
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if t, e := d.Token(); e != nil || t != json.Delim('{') {
		return r, false
	}
	fields := map[string]any{}
	for d.More() {
		k, e := d.Token()
		key, ok := k.(string)
		if !ok || e != nil {
			return r, false
		}
		if _, found := fields[key]; found {
			return r, false
		}
		val, e := d.Token()
		if e != nil {
			return r, false
		}
		fields[key] = val
	}
	if t, e := d.Token(); e != nil || t != json.Delim('}') {
		return r, false
	}
	if _, e := d.Token(); e != io.EOF {
		return r, false
	}
	r.At, _ = fields["at"].(string)
	if at, e := time.Parse(timestamp, r.At); e != nil || at.Format(timestamp) != r.At || fields["schema"] != schema {
		return r, false
	}
	delete(fields, "at")
	delete(fields, "schema")
	if schema == requestSchema {
		r.Origin, _ = fields["origin"].(string)
		if len(fields) != 6 || !hashRE.MatchString(r.Origin) {
			return r, false
		}
	} else if len(fields) != 5 {
		return r, false
	}
	for key, target := range map[string]*int64{
		"inputTokens": &r.Input, "outputTokens": &r.Output, "totalTokens": &r.Total,
		"cachedInputTokens": &r.CachedInput, "reasoningOutputTokens": &r.ReasoningOutput,
	} {
		num, ok := fields[key].(json.Number)
		if !ok {
			return r, false
		}
		n, e := num.Int64()
		if e != nil || n < 0 || n > 10000000000 || num.String() == "-0" {
			return r, false
		}
		*target = n
	}
	if r.Input+r.Output != r.Total || r.CachedInput > r.Input || r.ReasoningOutput > r.Output {
		return r, false
	}
	encoded, _ := json.Marshal(fields)
	if digest(string(encoded)) != ids[len(ids)-1] {
		return r, false
	}
	// Counts are not part of event identity. A changed value for a replay
	// must produce a conflict instead of increasing usage.
	r.ID = digest(schema + ":" + r.Turn + ":" + r.Request)
	return r, true
}

func read(root *os.Root, name string) (Record, bool) {
	var empty Record
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || !private(info) {
		return empty, false
	}
	f, err := root.Open(name)
	if err != nil {
		return empty, false
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) || !private(actual) {
		return empty, false
	}
	b, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
	if err != nil {
		return empty, false
	}
	return decode(name, b)
}

// Observation maps the private record to v1 using opaque keys only. The
// complete private counters remain available for reconciliation under M08.
func (r Record) Observation(worktreeID string) (json.RawMessage, error) {
	kind, schema := "codex.request", requestSchema
	if r.Request == "" && r.Origin == "" {
		kind, schema = "codex.turn", turnSchema
	} else if !hashRE.MatchString(r.Request) || !hashRE.MatchString(r.Origin) {
		return nil, ErrScope
	}
	at, err := time.Parse(timestamp, r.At)
	if err != nil || at.Format(timestamp) != r.At || !bindingRE.MatchString(worktreeID) ||
		!hashRE.MatchString(r.Turn) || r.ID != digest(schema+":"+r.Turn+":"+r.Request) ||
		r.CachedInput < 0 || r.CachedInput > r.Input || r.ReasoningOutput < 0 || r.ReasoningOutput > r.Output ||
		r.Input > 10000000000 || r.Output > 10000000000 || r.Input+r.Output != r.Total || r.Total > 10000000000 {
		return nil, ErrScope
	}
	proof := map[string]string{"basis": "measured", "adapter": "codex", "attempt_id": r.Turn}
	if r.Origin != "" {
		proof["evidence_id"] = r.Origin
	}
	return json.Marshal(map[string]any{
		"schema": "monitor-observation-v1", "worktree_id": worktreeID, "source": "codex",
		"id": r.ID, "type": kind, "time": r.At, "observed_at": r.At,
		"freshness": "unknown", "provenance": proof,
		"data": map[string]int64{"input_tokens": r.Input, "output_tokens": r.Output},
	})
}

// Scan validates a bounded ledger before delivery. Identity conflicts within
// the same scan are excluded regardless of directory iteration order.
func Scan(ctx context.Context, scope Scope) ([]Record, Report, error) {
	var out Report
	folder, err := scope.folder()
	if err != nil {
		return nil, out, ErrScope
	}
	info, err := os.Lstat(folder)
	if os.IsNotExist(err) {
		return nil, out, nil
	}
	if err != nil || !info.IsDir() || !private(info) || !canonical(folder) {
		return nil, out, ErrScope
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, out, ErrScope
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return nil, out, ErrScope
	}
	defer dir.Close()
	actual, err := dir.Stat()
	if err != nil || !os.SameFile(info, actual) || !private(actual) {
		return nil, out, ErrScope
	}
	names, err := dir.Readdirnames(maxEntries + 1)
	if err != nil && err != io.EOF {
		return nil, out, ErrScope
	}
	if len(names) > maxEntries {
		return nil, out, ErrLimit
	}
	slices.Sort(names)
	records := make(map[string]Record)
	order := make([]string, 0)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, out, err
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		row, ok := read(root, name)
		if !ok || !scope.Legacy && row.Request == "" {
			out.Invalid++
			continue
		}
		if old, found := records[row.ID]; found {
			if old.ID != "" {
				out.Conflicts++
			}
			records[row.ID] = Record{}
			continue
		}
		order = append(order, row.ID)
		records[row.ID] = row
	}
	rows := make([]Record, 0, len(order))
	for _, id := range order {
		if row := records[id]; row.ID != "" {
			rows = append(rows, row)
		}
	}
	return rows, out, ctx.Err()
}

// Import passes one consistent snapshot to a durable, idempotent sink. It must
// commit the scoped (worktree, source, ID) with the observation and return true
// only on a new insertion. Retry the same scope after interruption. No file is
// removed, modified or acknowledged before the receiver has committed.
func Import(ctx context.Context, scope Scope, accept func(context.Context, string, Record) (bool, error)) (Report, error) {
	if accept == nil {
		return Report{}, ErrScope
	}
	rows, out, err := Scan(ctx, scope)
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		inserted, err := accept(ctx, scope.WorktreeID, row)
		if err != nil {
			return out, err
		}
		if inserted {
			out.Imported++
		} else {
			out.Replayed++
		}
	}
	return out, nil
}
