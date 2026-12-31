package pyramid

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"unicode/utf8"
)

const (
	maxSmall   = 64 << 10
	maxFile    = 8 << 20
	maxBytes   = 64 << 20
	maxEntries = 20000
	maxDepth   = 32
)

type fileID struct{ device, inode uint64 }
type stamp struct {
	fileID
	size, changed int64
}

func identity(info os.FileInfo) fileID {
	st := info.Sys().(*syscall.Stat_t)
	return fileID{uint64(st.Dev), uint64(st.Ino)}
}

func version(info os.FileInfo) stamp {
	return stamp{identity(info), info.Size(), changeTime(info.Sys().(*syscall.Stat_t))}
}

func cleanAbsolute(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && utf8.ValidString(path) && !strings.ContainsAny(path, "\x00\r\n\u2028\u2029")
}

// located fails unless a path leads straight to where it says. Like refusal it
// tells a missing permission from the call that failed, since another look can
// come after the permission returned.
func located(path string) error {
	if !cleanAbsolute(path) {
		return ErrScope
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return refusal(err)
	}
	if resolved != path {
		return ErrScope
	}
	return nil
}

func canonical(path string) bool { return located(path) == nil }

// Also check directory identity on case-insensitive filesystems.
func external(root, path string) bool {
	if !cleanAbsolute(path) || path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
		return false
	}
	base, err := os.Stat(root)
	if err != nil {
		return false
	}
	for dir := path; ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil && os.SameFile(base, info) {
			return false
		}
		if filepath.Dir(dir) == dir {
			return true
		}
	}
}

func regular(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Sys().(*syscall.Stat_t).Nlink == 1
}

// refusal keeps a missing permission apart from a path that is gone or wrong.
func refusal(err error) error {
	if errors.Is(err, os.ErrPermission) {
		return ErrAccess
	}
	return ErrScope
}

// A place is a file, or a directory and those of its files whose name fits.
type place struct {
	path string
	fits *regexp.Regexp // all if nil
}

// Core opens these below .pyramid whenever they exist. That was measured for
// validate and inspect of every supported release. Neither ever opens
// graph.json, ready.json, history/index.json, a receipt or an archive.
var needed = []string{"plan.json", "state.json", "project.json", "head.json", "baseline.json", "assurance.json",
	"history/head.json", "history/records", "events", "handoffs", "reports"}

var (
	headName     = regexp.MustCompile(`^[0-9a-f]{64}\.head$`) // the last checkpoint of a task
	receiptName  = regexp.MustCompile(`^[0-9a-f]{64}(\.[0-9a-f]{16})?\.json$`)
	estimateName = regexp.MustCompile(`^[0-9a-f]{32}\.json$`)
)

// places lists what a read of this project can fail on. A source file is not
// among it, since Core then answers that it cannot confirm the evidence.
func (cfg Config) places(lock bool) []place {
	meta := filepath.Join(cfg.Root, ".pyramid")
	var all []place
	for _, name := range needed {
		all = append(all, place{filepath.Join(meta, name), nil})
	}
	if lock {
		all = append(all, place{filepath.Join(meta, "lock"), nil})
	}
	var plan struct {
		Policy json.RawMessage `json:"model_policy"` // nobody opens a receipt without one
	}
	if cfg.CollectUsage && readJSON(filepath.Join(meta, "plan.json"), maxFile, &plan) == nil && len(plan.Policy) > 0 {
		runs := filepath.Join(meta, "model-runs")
		all = append(all, place{runs, receiptName}, place{filepath.Join(runs, "estimates"), estimateName})
	}
	var p publication
	if p.readProject(meta) == nil {
		if own, err := (&Reader{config: cfg}).workspace(p.plan, p.created); err == nil {
			all = append(all, place{own, headName})
		}
	}
	return all
}

// reason returns ErrAccess in place of the error of a failed read if the user
// may not open something that the read needs. Core calls such a project
// damaged, incomplete or just unavailable, and an unfinished or busy change
// keeps the read from coming that far. A denied file that nothing opens and
// every other failure stay what they are.
func (cfg Config) reason(err error, lock bool) error {
	if err == nil || errors.Is(err, ErrAccess) || cfg.CheckpointDir == "" {
		return err
	}
	remaining := maxEntries
	var denied func(place) bool
	denied = func(at place) bool {
		info, err := os.Lstat(at.path)
		if err != nil || remaining == 0 {
			return errors.Is(err, os.ErrPermission)
		}
		remaining--
		f, _, err := open(at.path, info.IsDir())
		if err != nil {
			return errors.Is(err, ErrAccess)
		}
		defer f.Close()
		if !info.IsDir() {
			return false
		}
		names, _ := f.Readdirnames(remaining + 1)
		return slices.ContainsFunc(names, func(name string) bool {
			return (at.fits == nil || at.fits.MatchString(name)) && denied(place{filepath.Join(at.path, name), at.fits})
		})
	}
	if slices.ContainsFunc(cfg.places(lock), denied) {
		return ErrAccess
	}
	return err
}

// Never block opening a FIFO or follow a substituted final component.
// Check identity again on the descriptor before reading any bytes.
func open(path string, dir bool) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, refusal(err)
	}
	if (dir && !info.IsDir()) || (!dir && !regular(info)) {
		return nil, nil, ErrScope
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, refusal(err)
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(info, after) || (!dir && !regular(after)) {
		f.Close()
		return nil, nil, ErrChanged
	}
	return f, after, nil
}

func readFile(path string, limit int64) ([]byte, stamp, error) {
	f, info, err := open(path, false)
	if err != nil {
		return nil, stamp{}, err
	}
	defer f.Close()
	if info.Size() > limit {
		return nil, stamp{}, ErrLimit
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, stamp{}, ErrInvalid
	}
	if int64(len(data)) > limit {
		return nil, stamp{}, ErrLimit
	}
	if int64(len(data)) != info.Size() {
		return nil, stamp{}, ErrChanged
	}
	return data, version(info), nil
}

func readJSON(path string, limit int64, target any) error {
	data, _, err := readFile(path, limit)
	if err != nil {
		return err
	}
	return decode(data, target)
}

func decode(data []byte, target any) error {
	if !utf8.Valid(data) {
		return ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if first, err := d.Token(); err != nil || first != json.Delim('{') || !uniqueFields(d, '{', 1) || json.Unmarshal(data, target) != nil {
		return ErrInvalid
	}
	return nil
}

// encoding/json merges repeated objects and accepts case-insensitive field
// names. Reject ambiguous fields before binding a response to a publication.
func uniqueFields(d *json.Decoder, open json.Delim, depth int) bool {
	if depth > maxDepth {
		return false
	}
	seen := make(map[string]bool)
	for d.More() {
		if open == '{' {
			token, err := d.Token()
			name, ok := token.(string)
			key := strings.ToLower(name)
			if err != nil || !ok || seen[key] {
				return false
			}
			seen[key] = true
		}
		value, err := d.Token()
		if err != nil {
			return false
		}
		if nested, ok := value.(json.Delim); ok && !uniqueFields(d, nested, depth+1) {
			return false
		}
	}
	_, err := d.Token()
	return err == nil
}

// ResourceRecord identifies Core's advisory resource registry, its public
// projection, and the temporary files used for their atomic replacement.
// The monitor does not consume them. Never exempt the whole local directory:
// it also holds the storage transaction marker.
func ResourceRecord(meta, path string) bool {
	rel, ok := strings.CutPrefix(path, meta+"/")
	if !ok {
		return false
	}
	switch rel {
	case "resource-claims.json", "local-v1/resources.json", "local-v1/resources.commit.json":
		return true
	}
	temp, ok := strings.CutPrefix(rel, "local-v1/.local-write-")
	return ok && !strings.Contains(temp, "/")
}

// ResourceParent directories change timestamps on every registry replace.
// Track their identities, permissions and individual non-registry children.
func ResourceParent(meta, path string) bool {
	return path == meta || path == meta+"/local-v1"
}

// Inventory only names and file metadata. Read no source, history payload,
// checkpoint object or generated projection in this traversal. Account for
// directory entries before descending to bound allocation as well as I/O.
func inventory(ctx context.Context, root string) ([32]byte, error) {
	return inventoryTree(ctx, root, "")
}

// Only the project inventory names an archive directory. Neither Core nor
// Monitor reads its payloads. Keep their stamps and every structural limit,
// but reserve the aggregate byte budget for the current publication.
func inventoryTree(ctx context.Context, root, archiveDir string) ([32]byte, error) {
	h := sha256.New()
	entries, remaining := maxEntries, int64(maxBytes)
	var visit func(string, int, bool) error
	visit = func(path string, depth int, archived bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > maxDepth {
			return ErrLimit
		}
		resource := archiveDir != "" && depth <= 2 && ResourceRecord(root, path)
		info, err := os.Lstat(path)
		if resource && os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return refusal(err)
		}
		// Retain size, entry and file-type limits even for advisory records.
		if archiveDir != "" && info.IsDir() && ResourceParent(root, path) {
			fmt.Fprintf(h, "%q %v %v\n", path, identity(info), info.Mode())
		} else if !resource || info.IsDir() {
			fmt.Fprintf(h, "%q %v\n", path, version(info))
		}
		if !info.IsDir() {
			if depth == 0 || !regular(info) {
				return ErrScope
			}
			if !archived {
				remaining -= info.Size()
			}
			if info.Size() > maxFile || remaining < 0 {
				return ErrLimit
			}
			return nil
		}
		f, _, err := open(path, true)
		if err != nil {
			return err
		}
		names, err := f.Readdirnames(entries + 1)
		f.Close()
		if err != nil && err != io.EOF {
			return refusal(err)
		}
		entries -= len(names)
		if entries < 0 {
			return ErrLimit
		}
		slices.Sort(names)
		archived = archived || path == archiveDir
		for _, name := range names {
			if err := visit(filepath.Join(path, name), depth+1, archived); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(root, 0, false); err != nil {
		return [32]byte{}, err
	}
	var result [32]byte
	copy(result[:], h.Sum(nil))
	return result, nil
}
