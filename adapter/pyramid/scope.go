package pyramid

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Stable across graph updates. Never expose this identity or the stamps
// below in protocol observations.
type binding struct {
	root, marker, admin, common, meta fileID
	head, plan, created               string
	interpreter                       stamp
	scripts                           [32]byte
}

type publication struct {
	binding
	commit                string
	headVersion           stamp
	context               Context
	event                 string
	metadata, checkpoints [32]byte
}

func (r *Reader) inspect(ctx context.Context) (publication, error) {
	var p publication
	if err := ctx.Err(); err != nil {
		return p, err
	}
	if err := r.git(ctx, &p); err != nil {
		return p, err
	}
	if err := r.installation(ctx, &p); err != nil {
		return p, err
	}
	dir := filepath.Join(r.config.Root, ".pyramid")
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return p, ErrScope
	}
	p.meta = identity(info)
	p.metadata, err = inventory(ctx, dir)
	if err != nil {
		return p, err
	}
	var head struct {
		Schema  string
		Context nativeContext
		Event   struct{ ID string }
	}
	if err := p.readProject(dir); err != nil {
		return p, err
	}
	if err := readJSON(filepath.Join(dir, "head.json"), maxSmall, &head); err != nil {
		return p, err
	}
	p.context, p.event = head.Context.value(), head.Event.ID
	if head.Schema != "pyramid-head-v1" || !p.context.valid() || p.plan != p.context.PlanID || !key.MatchString(p.event) {
		return p, ErrInvalid
	}
	p.checkpoints, err = r.checkpoints(ctx, p.plan, p.created)
	return p, err
}

func (p *publication) readProject(dir string) error {
	var project struct {
		Schema  string
		Format  int    `json:"format_version"`
		Plan    string `json:"plan_id"`
		Created string `json:"created_at"`
	}
	if err := readJSON(filepath.Join(dir, "project.json"), maxSmall, &project); err != nil {
		return err
	}
	p.plan, p.created = project.Plan, project.Created
	if project.Schema != "pyramid-project-v1" || project.Format != 3 || p.created == "" || strings.ContainsAny(p.created, "\u2028\u2029") || !key.MatchString(p.plan) {
		return ErrInvalid
	}
	return nil
}

func (r *Reader) installation(ctx context.Context, p *publication) error {
	cfg := r.config
	python, err := os.Lstat(cfg.Python)
	if err != nil || !canonical(cfg.Python) || !regular(python) || python.Mode().Perm()&0111 == 0 || !canonical(cfg.Runtime) {
		return ErrRuntime
	}
	p.interpreter = version(python)
	var manifest struct{ Name, Version string }
	file := filepath.Join(cfg.Runtime, ".codex-plugin", "plugin.json")
	script := filepath.Join(cfg.Runtime, "scripts", "pyramid.py")
	main, err := os.Lstat(script)
	if err != nil || !regular(main) || !canonical(file) || readJSON(file, maxSmall, &manifest) != nil ||
		manifest.Name != "pyramid-task" || manifest.Version != "5.3.0" || !canonical(script) {
		return ErrRuntime
	}
	p.scripts, err = inventory(ctx, filepath.Dir(script))
	return err
}

// Match Core's compact, UTF-8, unescaped canonical JSON array. Restrict the
// walk to this one workspace. Its private heads advance independently.
func (r *Reader) checkpoints(ctx context.Context, plan, created string) ([32]byte, error) {
	var zero [32]byte
	base := r.config.CheckpointDir
	for parent := base; ; parent = filepath.Dir(parent) {
		info, err := os.Lstat(parent)
		if err == nil {
			if !info.IsDir() || !canonical(parent) {
				return zero, ErrScope
			}
			if parent != base {
				return zero, nil
			}
			break
		}
		if !os.IsNotExist(err) || filepath.Dir(parent) == parent {
			return zero, ErrScope
		}
	}
	path, err := r.workspace(plan, created)
	if err != nil {
		return zero, err
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return zero, nil
	}
	return inventory(ctx, path)
}

func (r *Reader) workspace(plan, created string) (string, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode([]string{r.config.Root, plan, created}); err != nil {
		return "", ErrInvalid
	}
	digest := sha256.Sum256(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
	return filepath.Join(r.config.CheckpointDir, fmt.Sprintf("%x", digest)), nil
}

var commitID = regexp.MustCompile("^[a-f0-9]{40}([a-f0-9]{24})?$")

func (r *Reader) git(ctx context.Context, p *publication) error {
	root := r.config.Root
	marker := filepath.Join(root, ".git")
	top, err := os.Lstat(root)
	if err != nil || !top.IsDir() || !canonical(root) {
		return ErrScope
	}
	dot, err := os.Lstat(marker)
	if err != nil || (!dot.IsDir() && !regular(dot)) {
		return ErrScope
	}
	p.root, p.marker = identity(top), identity(dot)
	output, err := r.invoke(ctx, root, "/usr/bin/git", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null",
		"rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-common-dir", "--revs-only", "HEAD")
	if errors.Is(err, ErrInvalid) {
		return ErrScope
	}
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	// Unborn branches have no object to print.
	if (len(lines) != 3 && len(lines) != 4) || lines[0] != root {
		return ErrScope
	}
	if len(lines) == 4 {
		if !commitID.MatchString(lines[3]) {
			return ErrScope
		}
		p.commit = lines[3]
	}
	admin, common := lines[1], lines[2]
	if !canonical(admin) || !canonical(common) {
		return ErrScope
	}
	if dot.IsDir() {
		if admin != marker || common != marker {
			return ErrScope
		}
	} else {
		if filepath.Dir(admin) != filepath.Join(common, "worktrees") {
			return ErrScope
		}
		back, _, err := readFile(filepath.Join(admin, "gitdir"), maxSmall)
		if err != nil || strings.TrimSuffix(string(back), "\n") != marker {
			return ErrScope
		}
	}
	adminInfo, err := os.Lstat(admin)
	if err != nil || !adminInfo.IsDir() {
		return ErrScope
	}
	commonInfo, err := os.Lstat(common)
	if err != nil || !commonInfo.IsDir() {
		return ErrScope
	}
	p.admin, p.common = identity(adminInfo), identity(commonInfo)
	head, stamp, err := readFile(filepath.Join(admin, "HEAD"), maxSmall)
	if err != nil {
		return err
	}
	p.head, p.headVersion = strings.TrimSuffix(string(head), "\n"), stamp
	if !strings.HasPrefix(p.head, "ref: refs/heads/") && (p.commit == "" || p.head != p.commit) {
		return ErrScope
	}
	return nil
}
