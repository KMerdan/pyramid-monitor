package pyramid

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

var errHistoryObject = errors.New("Git cannot read a historical object")

const maxSourcePaths = 100000

// A tracked path or an explicit file input takes precedence over this list.
var generatedDirs = []string{"node_modules", "__pycache__", ".venv", "venv", ".pytest_cache", ".mypy_cache", ".ruff_cache", "target"}

// Git can exit successfully after skipping an inaccessible directory. Keep
// diagnostics local. A missing historical object is handled by the reader's
// baseline checks and must not hide changes relative to the index.
func sourceOutput(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	var stderr limitedOutput
	data, err := capture(ctx, cmd, maxFile, &stderr)
	if errors.Is(err, ErrLimit) || ctx.Err() != nil {
		return nil, err
	}
	msg := stderr.buf.Bytes()
	if err != nil && bytes.Contains(msg, []byte("unable to open loose object ")) {
		return nil, errHistoryObject
	}
	for line := range bytes.Lines(msg) {
		if err == nil && bytes.HasPrefix(line, []byte("error: unable to open object pack directory:")) {
			continue // already checked independently of the worktree listing
		}
		if bytes.Contains(line, []byte("could not open directory ")) || bytes.Contains(line, []byte(": Permission denied")) || bytes.Contains(line, []byte(": Operation not permitted")) {
			return nil, ErrAccess
		}
	}
	return data, err
}

// SourcePaths lists candidates for invalidation, never a proof verdict. Call
// only after Probe has checked the Git binding. Keep the index read-only.
func (cfg Config) SourcePaths(ctx context.Context) ([]string, error) {
	r := Reader{config: cfg, run: sourceOutput}
	git := func(args ...string) ([]byte, error) {
		return r.invoke(ctx, queryTimeout, cfg.Root, "/usr/bin/git",
			append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.untrackedCache=false"}, args...)...)
	}
	var paths []string
	add := func(data []byte, status bool) error {
		for len(data) > 0 {
			name, rest, ok := bytes.Cut(data, []byte{0})
			if !ok {
				return ErrInvalid
			}
			data = rest
			if status {
				if len(name) < 4 || name[2] != ' ' {
					return ErrInvalid
				}
				name = name[3:] // --no-renames ensures one path per record
			}
			path := strings.TrimSuffix(string(name), "/")
			if !filepath.IsLocal(path) || filepath.Clean(path) != path || path == "." || path == ".git" || strings.HasPrefix(path, ".git/") {
				return ErrScope
			}
			if len(paths) >= maxSourcePaths {
				return ErrLimit
			}
			paths = append(paths, path)
		}
		return nil
	}
	// A repository-local clean filter can run project code during status.
	// In that case use index names only and let the caller compare metadata.
	settings, err := git("config", "--name-only", "--null", "--list")
	if err != nil {
		return nil, err
	}
	status := !bytes.Contains(bytes.ToLower(settings), []byte("filter."))
	var data []byte
	if status {
		data, err = git("status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=no", "--ignore-submodules=dirty", "--", ".", ":(exclude,top).pyramid")
		if errors.Is(err, errHistoryObject) {
			status = false
			data, err = git("ls-files", "-z", "--modified", "--", ".", ":(exclude,top).pyramid")
		}
	} else {
		data, err = git("ls-files", "-z", "--cached", "--", ".", ":(exclude,top).pyramid")
	}
	if err != nil {
		return nil, err
	}
	if err = add(data, status); err != nil {
		return nil, err
	}

	// Excludes apply only to untracked paths. A tracked fixture with a
	// generated directory name is still a source.
	others := []string{"ls-files", "-z", "--others"}
	for _, dir := range generatedDirs {
		others = append(others, "--exclude="+dir+"/")
	}
	data, err = git(append(others, "--exclude-standard", "--", ".", ":(exclude,top).pyramid")...)
	if err != nil {
		return nil, err
	}
	if err = add(data, false); err != nil {
		return nil, err
	}
	if cfg.Runtime != "" {
		inputs, err := cfg.proofPaths(&paths)
		if err != nil {
			return nil, err
		}
		if len(inputs) > 0 {
			data, err = git(append(append(others, "--cached", "--"), inputs...)...)
			if err != nil {
				return nil, err
			}
			if err = add(data, false); err != nil {
				return nil, err
			}
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

// Explicitly scoped verification inputs can be ignored by Git. Restrict
// expansion to the declared prefix. Broad patterns use ordinary Git scope.
func (cfg Config) proofPaths(paths *[]string) ([]string, error) {
	var plan struct {
		Nodes []struct {
			Selection string
			Evidence  []struct{ Verification struct{ Inputs []string } } `json:"required_evidence"`
		}
	}
	file := filepath.Join(cfg.Root, ".pyramid", "plan.json")
	if _, err := os.Lstat(file); os.IsNotExist(err) {
		return nil, nil
	}
	if err := readJSON(file, maxFile, &plan); err != nil {
		if errors.Is(err, ErrInvalid) {
			return nil, nil
		}
		return nil, err
	}
	var patterns []string
	for _, n := range plan.Nodes {
		if n.Selection != "primary" {
			continue
		}
		for _, e := range n.Evidence {
			for _, s := range e.Verification.Inputs {
				name := filepath.Clean(s)
				first, _, _ := strings.Cut(name, "/")
				parts := strings.Split(s, "/")
				if !filepath.IsLocal(s) || name == "." || slices.Contains(parts, "..") || strings.ContainsAny(s, "\\\x00") || strings.ContainsAny(first, "*?[") ||
					first == ".git" || first == ".pyramid" || name == "docs/tasks" || strings.HasPrefix(name, "docs/tasks/") {
					continue
				}
				if len(*paths)+len(patterns) >= maxSourcePaths {
					return nil, ErrLimit
				}
				// A named file counts even inside a pruned generated tree.
				if !strings.ContainsAny(name, "*?[") && slices.ContainsFunc(parts, func(p string) bool { return slices.Contains(generatedDirs, p) }) {
					*paths = append(*paths, name)
					continue
				}
				patterns = append(patterns, ":(top,glob)"+name)
			}
		}
	}
	slices.Sort(patterns)
	return slices.Compact(patterns), nil
}
