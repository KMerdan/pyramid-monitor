package pyramid

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

func canonical(path string) bool {
	if !cleanAbsolute(path) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == path
}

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

// Never block opening a FIFO or follow a substituted final component.
// Check identity again on the descriptor before reading any bytes.
func open(path string, dir bool) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || (dir && !info.IsDir()) || (!dir && !regular(info)) {
		return nil, nil, ErrScope
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, ErrScope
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

// Inventory only names and file metadata. Read no source, history payload,
// checkpoint object or generated projection in this traversal. Account for
// directory entries before descending to bound allocation as well as I/O.
func inventory(ctx context.Context, root string) ([32]byte, error) {
	h := sha256.New()
	entries, remaining := maxEntries, int64(maxBytes)
	var visit func(string, int) error
	visit = func(path string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > maxDepth {
			return ErrLimit
		}
		info, err := os.Lstat(path)
		if err != nil {
			return ErrScope
		}
		fmt.Fprintf(h, "%q %v\n", path, version(info))
		if !info.IsDir() {
			if depth == 0 || !regular(info) {
				return ErrScope
			}
			remaining -= info.Size()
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
			return ErrScope
		}
		entries -= len(names)
		if entries < 0 {
			return ErrLimit
		}
		slices.Sort(names)
		for _, name := range names {
			if err := visit(filepath.Join(path, name), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(root, 0); err != nil {
		return [32]byte{}, err
	}
	var result [32]byte
	copy(result[:], h.Sum(nil))
	return result, nil
}
