// Command monitorctl manages only the opt-in macOS per-user LaunchAgent.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/KMerdan/pyramid-monitor/internal/version"
	"golang.org/x/sys/unix"
)

const usage = `usage: monitorctl install|configure -grant ID=ABSOLUTE_ROOT [-grant ...]
           [-runtime DIR -python FILE -checkpoints DIR [-receipts] [-activity DIR]] [-codex-home DIR]
           [-codex-sessions DIR] [-claude-projects DIR] [-opencode-db FILE]
       monitorctl status|diagnose|stop|start|restart|update|rollback|recover|uninstall
       monitorctl --version`

type settings struct {
	Current, Previous string
	Enabled           bool
	Args              []string
}

var grantID = regexp.MustCompile("^[0-9a-f]{32}$")

func validArgs(args []string) bool {
	seen := map[string]bool{}
	ids := map[string]bool{}
	histories := map[string]bool{}
	for len(args) > 0 {
		key := args[0]
		args = args[1:]
		if key != "-grant" && key != "-codex-sessions" && key != "-claude-projects" && key != "-opencode-db" && seen[key] {
			return false
		}
		seen[key] = true
		if key == "-receipts" {
			continue
		}
		if len(args) == 0 {
			return false
		}
		value := args[0]
		args = args[1:]
		switch key {
		case "-grant":
			id, path, ok := strings.Cut(value, "=")
			if !ok || !grantID.MatchString(id) || ids[id] {
				return false
			}
			ids[id] = true
			value = path
		case "-codex-sessions", "-claude-projects", "-opencode-db":
			if len(histories) >= 16 || histories[value] || filepath.Clean(value) != value {
				return false
			}
			histories[value] = true
		case "-runtime", "-python", "-checkpoints", "-codex-home", "-activity":
		default:
			return false
		}
		if !filepath.IsAbs(value) || !utf8.ValidString(value) || strings.IndexFunc(value, unicode.IsControl) != -1 {
			return false
		}
	}
	return len(ids) > 0 && seen["-runtime"] == seen["-python"] && seen["-runtime"] == seen["-checkpoints"] && (seen["-runtime"] || !seen["-receipts"] && !seen["-activity"])
}

func (m *manager) save(s settings) error {
	data, err := json.Marshal(s)
	if err != nil || len(data) > 1<<20 {
		return unsafePath
	}
	return atomicFile(filepath.Join(m.base, "service.json"), data)
}

func (m *manager) lock() (*os.File, error) {
	resolved, err := filepath.EvalSymlinks(m.home)
	if err != nil || resolved != m.home || !filepath.IsAbs(resolved) {
		return nil, unsafePath
	}
	library := filepath.Join(m.home, "Library")
	for _, path := range []string{library, filepath.Dir(m.plist), filepath.Dir(m.base), m.base, filepath.Join(m.base, "versions")} {
		if err := directory(path, path == m.base || filepath.Dir(path) == m.base); err != nil {
			return nil, err
		}
	}
	f, err := os.Open(m.base)
	if err != nil {
		return nil, err
	}
	if unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		f.Close()
		return nil, errors.New("another monitorctl operation is running")
	}
	return f, nil
}

func (m *manager) inspect(s settings, out io.Writer, diagnose bool) error {
	present, err := m.plistPresent(s)
	if err != nil {
		return err
	}
	loaded, err := m.loaded()
	if err != nil {
		return err
	}
	link, _ := os.Readlink(filepath.Join(m.base, "current"))
	consistent := link == filepath.Join("versions", s.Current) && present == s.Enabled
	healthy := loaded && m.reachable(s)
	fmt.Fprintf(out, "version=%s protocol=1.0 enabled=%t loaded=%t snapshot=%t consistent=%t\n", s.Current, s.Enabled, loaded, healthy, consistent)
	if diagnose {
		ok := verify(m.release(s.Current), s.Current) == nil
		available := s.Previous != "" && verifyRollback(m.release(s.Previous), s.Previous) == nil
		fmt.Fprintf(out, "checksums_and_versions=%t rollback_available=%t transport=unix\n", ok, available)
		if !ok {
			return badRelease
		}
	}
	if !consistent || loaded != s.Enabled || s.Enabled && !healthy {
		return errors.New("service needs attention, inspect grants and run recover")
	}
	return nil
}

// Remove only directories that are empty. A failed copy, Finder metadata or
// another owner's file may remain. Never erase leftovers by name or prefix.
func prune(dir string) (retained bool, err error) {
	err = unix.Rmdir(dir)
	if errors.Is(err, unix.ENOTEMPTY) {
		return true, nil
	}
	return false, err
}

func (m *manager) uninstall(s settings) (retained bool, err error) {
	versions := filepath.Join(m.base, "versions")
	entries, err := os.ReadDir(versions)
	if err != nil {
		return false, err
	}
	// Validate the complete plan before touching any release or the agent.
	var releases [][]string
	for _, e := range entries {
		if !e.IsDir() || !releaseVersion.MatchString(e.Name()) {
			continue
		}
		dir := m.release(e.Name())
		if _, err := os.Lstat(filepath.Join(dir, "SHA256SUMS")); os.IsNotExist(err) {
			continue // No manifest to establish ownership, or already cleaned.
		}
		info, err := e.Info()
		if err != nil || !owned(info) || info.Mode().Perm() != 0700 {
			return false, unsafePath
		}
		files, err := releaseFiles(dir, e.Name(), true)
		if err != nil {
			return false, err
		}
		releases = append(releases, files)
	}
	if err := m.stop(s); err != nil {
		return false, err
	}
	if s.Enabled {
		s.Enabled = false
		if err := m.save(s); err != nil {
			return false, err
		}
	}
	for _, files := range releases {
		for _, path := range files {
			if err := unix.Unlink(path); err != nil {
				return false, err
			}
		}
		if _, err := prune(filepath.Dir(files[0])); err != nil {
			return false, err
		}
	}
	if _, err := prune(versions); err != nil {
		return false, err
	}
	for _, name := range []string{"current", "service.json"} {
		if err := unix.Unlink(filepath.Join(m.base, name)); err != nil && !os.IsNotExist(err) {
			return false, err
		}
	}
	return prune(m.base)
}

// service.json is the last committed configuration. An interruption before
// its atomic replacement is recoverable with the previous release and grants.
func (m *manager) transition(old, next settings) error {
	if err := m.stop(old); err != nil {
		return err
	}
	err := m.activate(next)
	if err == nil {
		err = m.save(next)
	}
	if err == nil {
		return nil
	}
	if m.stop(next) != nil || m.activate(old) != nil {
		return errors.Join(err, errors.New("repair the local state and run recover"))
	}
	return errors.Join(err, errors.New("restored the previous configuration"))
}

func (m *manager) run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	action, opts := args[0], args[1:]
	switch action {
	case "install", "configure":
		if !validArgs(opts) {
			return errors.New(usage)
		}
	case "status", "diagnose", "start", "stop", "restart", "update", "rollback", "recover", "uninstall":
		if len(opts) > 0 {
			return errors.New(usage)
		}
	default:
		return errors.New(usage)
	}
	if _, err := os.Lstat(m.base); os.IsNotExist(err) && action != "install" {
		return errors.New("service is not installed")
	}
	lock, err := m.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	target, err := os.Readlink(filepath.Join(m.base, "current"))
	if !os.IsNotExist(err) && (err != nil || action == "install" ||
		!strings.HasPrefix(target, "versions/") || !releaseVersion.MatchString(strings.TrimPrefix(target, "versions/"))) {
		return unsafePath
	}
	var old settings
	raw, err := file(filepath.Join(m.base, "service.json"), 1<<20, true)
	if action == "install" {
		if !os.IsNotExist(err) {
			return errors.New("installation exists, use update or recover")
		}
		if _, err := os.Lstat(m.plist); !os.IsNotExist(err) {
			return unsafePath
		}
		if loaded, err := m.loaded(); err != nil || loaded {
			return unsafePath
		}
		if err := m.stage(); err != nil {
			return err
		}
		old = settings{Current: m.version, Args: opts}
		if err := m.save(old); err != nil {
			return err
		}
	} else if err != nil || json.Unmarshal(raw, &old) != nil || !releaseVersion.MatchString(old.Current) ||
		old.Previous != "" && !releaseVersion.MatchString(old.Previous) || !validArgs(old.Args) {
		return unsafePath
	}
	next := old
	switch action {
	case "status", "diagnose":
		return m.inspect(old, out, action == "diagnose")
	case "start":
		if old.Enabled {
			return m.inspect(old, out, false)
		}
		next.Enabled = true
	case "install", "restart":
		next.Enabled = true
	case "stop":
		next.Enabled = false
	case "configure":
		if old.Enabled {
			return errors.New("stop before changing grants")
		}
		next.Args = opts
	case "update":
		if m.version == old.Current {
			return errors.New("version already installed")
		}
		if err := m.stage(); err != nil {
			return err
		}
		next.Previous, next.Current = old.Current, m.version
	case "rollback":
		if old.Previous == "" {
			return errors.New("no previous version")
		}
		if err := verifyRollback(m.release(old.Previous), old.Previous); err != nil {
			return err
		}
		next.Current, next.Previous = old.Previous, old.Current
	case "uninstall":
		retained, err := m.uninstall(old)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "uninstalled, registration data retained")
		if retained {
			fmt.Fprintln(out, "other installation files retained, inspect private copies before reinstalling")
		}
		return nil
	}
	if err := m.transition(old, next); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s version=%s enabled=%t\n", action, next.Current, next.Enabled)
	return nil
}

func run(args []string, out io.Writer) error {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(out, version.String("monitorctl"))
		return nil
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(out, usage)
		return nil
	}
	account, err := user.Current()
	if err != nil || runtime.GOOS != "darwin" || os.Geteuid() == 0 || account.HomeDir != os.Getenv("HOME") {
		return errors.New("use your own unprivileged macOS login")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return newManager(account.HomeDir, filepath.Dir(self), version.Number, launchctl).run(args, out)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		var path *os.PathError
		var link *os.LinkError
		if errors.As(err, &path) || errors.As(err, &link) {
			err = unsafePath
		}
		fmt.Fprintln(os.Stderr, "monitorctl:", err)
		os.Exit(1)
	}
}
