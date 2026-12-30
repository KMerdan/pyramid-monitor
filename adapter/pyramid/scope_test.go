package pyramid

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestInvalidBinding(t *testing.T) {
	cfg := disposable(t)
	synthetic(t, cfg)
	local := filepath.Join(cfg.Root, "python")
	write(t, local, "PRIVATE")
	must(t, os.Chmod(local, 0700))
	alias := filepath.Join(filepath.Dir(cfg.Root), "alias")
	must(t, os.Symlink(local, alias))
	for _, test := range []struct {
		name string
		edit func(*Config)
		want error
	}{
		{"missing-runtime", func(c *Config) { c.Runtime = filepath.Join(c.Runtime, "absent") }, ErrRuntime},
		{"missing-interpreter", func(c *Config) { c.Python = filepath.Join(c.Runtime, "absent") }, ErrRuntime},
		{"relative-interpreter", func(c *Config) { c.Python = "python3" }, ErrRuntime},
		{"local-interpreter", func(c *Config) { c.Python = local }, ErrRuntime},
		{"local-alias", func(c *Config) { c.Python = alias }, ErrRuntime},
		{"project-runtime", func(c *Config) { c.Runtime = cfg.Root }, ErrRuntime},
		{"project-checkpoints", func(c *Config) { c.CheckpointDir = filepath.Join(cfg.Root, "private") }, ErrScope},
		{"project-usage", func(c *Config) { c.ActivityDir = filepath.Join(cfg.Root, "usage") }, ErrScope},
		{"relative-usage", func(c *Config) { c.ActivityDir = "usage" }, ErrScope},
		{"non-opaque-binding", func(c *Config) { c.WorktreeID = "/tmp/PRIVATE" }, ErrScope},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := cfg
			test.edit(&bad)
			log := &trace{cfg: bad, t: t}
			if _, err := bind(t.Context(), bad, log.run); err != test.want || len(log.calls) > 0 {
				t.Fatalf("unexpected call or failure: %v", err)
			}
		})
	}
}

func TestUnsafeMetadata(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*testing.T, string, Config)
		want error
	}{
		{"file-link", func(t *testing.T, dir string, c Config) {
			must(t, os.Symlink(filepath.Join(c.Root, "tracked"), filepath.Join(dir, "unsafe")))
		}, ErrScope},
		{"hard-link", func(t *testing.T, dir string, c Config) {
			must(t, os.Link(filepath.Join(c.Root, "tracked"), filepath.Join(dir, "unsafe")))
		}, ErrScope},
		{"fifo", func(t *testing.T, dir string, c Config) { must(t, syscall.Mkfifo(filepath.Join(dir, "unsafe"), 0600)) }, ErrScope},
		{"metadata-directory", func(t *testing.T, dir string, c Config) { redirect(t, dir) }, ErrScope},
		{"nested-directory", func(t *testing.T, dir string, c Config) { redirect(t, filepath.Join(dir, "events")) }, ErrScope},
		{"checkpoint-link", func(t *testing.T, dir string, c Config) {
			path := checkpointFile(c)
			must(t, os.MkdirAll(filepath.Dir(path), 0700))
			must(t, os.Symlink(filepath.Join(c.Root, "tracked"), path))
		}, ErrScope},
		{"checkpoint-base", func(t *testing.T, dir string, c Config) { must(t, os.Symlink(c.Root, c.CheckpointDir)) }, ErrScope},
		{"missing-manifest", func(t *testing.T, dir string, c Config) {
			must(t, os.Rename(filepath.Join(dir, "project.json"), filepath.Join(dir, "backup")))
		}, ErrScope},
		{"oversized", func(t *testing.T, dir string, c Config) {
			path := filepath.Join(dir, "large")
			write(t, path, "")
			must(t, os.Truncate(path, maxFile+1))
		}, ErrLimit},
		{"deep", func(t *testing.T, dir string, c Config) {
			must(t, os.MkdirAll(filepath.Join(dir, strings.Repeat("d/", maxDepth+1)), 0700))
		}, ErrLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := disposable(t)
			log := synthetic(t, cfg)
			r := log.reader()
			test.edit(t, filepath.Join(cfg.Root, ".pyramid"), cfg)
			rejected(t, r, test.want)
			if len(log.calls) > 0 {
				t.Fatal("executed runtime before checking metadata")
			}
		})
	}
}

func TestForeignEvent(t *testing.T) {
	cfg := disposable(t)
	log := synthetic(t, cfg)
	path := filepath.Join(cfg.Root, ".pyramid/events/ev1.json")
	content, err := os.ReadFile(path)
	must(t, err)
	write(t, path, strings.ReplaceAll(string(content), "PLAN-001", "PLAN-OTHER"))
	before := recordedState(t, cfg)
	rejected(t, log.reader(), ErrChanged)
	if recordedState(t, cfg) != before {
		t.Fatal("wrote to invalid source")
	}
}
