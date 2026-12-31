package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/service"
	"golang.org/x/sys/unix"
)

const label = "io.github.kmerdan.pyramid-monitor"

type manager struct {
	home, base, plist, domain string
	bundle, version           string
	launch                    func(...string) (string, error)
}

func newManager(home, bundle, version string, launch func(...string) (string, error)) *manager {
	return &manager{home: home, base: filepath.Join(home, "Library", "Application Support", "Pyramid Monitor"),
		plist: filepath.Join(home, "Library", "LaunchAgents", label+".plist"), domain: fmt.Sprintf("gui/%d", os.Geteuid()),
		bundle: bundle, version: version, launch: launch}
}

func (m *manager) release(version string) string {
	return filepath.Join(m.base, "versions", version)
}

// Never forward launchctl output to logs. It can include local grant paths.
func launchctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/launchctl", args...).Output()
	if args[0] == "print" && err != nil && ctx.Err() == nil {
		var exit *exec.ExitError
		// Missing service. Other failures must not be confused with a stopped job.
		if errors.As(err, &exit) && (exit.ExitCode() == 113 || exit.ExitCode() == 3) {
			return "", nil
		}
	}
	return string(out), err
}

func (m *manager) loaded() (bool, error) {
	out, err := m.launch("print", m.domain+"/"+label)
	if err != nil || out == "" {
		return false, err
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "path = "+m.plist {
			return true, nil
		}
	}
	return false, errors.New("the loaded job could not be identified, leaving it untouched")
}

// Live readers answer interactive snapshot requests and run two bounded
// checkout sweeps. Use launchd's standard scheduling for those jobs only.
// Keep the original bytes when restoring another controller's release so
// that it can still identify, stop and replace its own agent.
func (m *manager) agentFor(s settings) []byte {
	return m.agentBytes(s.Args, s.Current == m.version && slices.Contains(s.Args, "-runtime"))
}

func (m *manager) agentBytes(args []string, live bool) []byte {
	kind := "Background"
	if live {
		kind = "Standard"
	}
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + label + `</string>
<key>ProgramArguments</key><array>
`)
	for _, arg := range append([]string{filepath.Join(m.base, "current", "monitord"), "serve"}, args...) {
		buf.WriteString("<string>")
		xml.EscapeText(&buf, []byte(arg))
		buf.WriteString("</string>\n")
	}
	buf.WriteString(`</array>
<key>EnvironmentVariables</key><dict><key>HOME</key><string>`)
	xml.EscapeText(&buf, []byte(m.home))
	buf.WriteString(`</string></dict>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>ThrottleInterval</key><integer>15</integer>
<key>ExitTimeOut</key><integer>30</integer>
<key>ProcessType</key><string>` + kind + `</string>
<key>Umask</key><integer>63</integer>
<key>StandardOutPath</key><string>/dev/null</string>
<key>StandardErrorPath</key><string>/dev/null</string>
</dict></plist>
`)
	return buf.Bytes()
}

func (m *manager) plistPresent(s settings) (bool, error) {
	b, err := file(m.plist, 1<<20, true)
	if os.IsNotExist(err) {
		return false, nil
	}
	// An update can meet either the legacy launch agent or a live one
	// from a previous version. Match the exact arguments and all other keys.
	if err != nil || !(bytes.Equal(b, m.agentBytes(s.Args, false)) ||
		slices.Contains(s.Args, "-runtime") && bytes.Equal(b, m.agentBytes(s.Args, true))) {
		return false, errors.New("unrecognized agent file, leaving it untouched")
	}
	return true, nil
}

func (m *manager) reachable(s settings) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i, v := range s.Args {
		if v == "-grant" {
			id, _, _ := strings.Cut(s.Args[i+1], "=")
			return service.Consume(ctx, m.home, id, false, io.Discard) == nil
		}
	}
	return false
}

func wait(limit time.Duration, ready func() bool) bool {
	end := time.Now().Add(limit)
	for {
		if ready() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// A stopped job has neither an active launchd entry nor a plist that would
// start it at next login. Never kill processes by name or a cached PID.
func (m *manager) stop(s settings) error {
	present, err := m.plistPresent(s)
	if err != nil {
		return err
	}
	active, err := m.loaded()
	if err != nil {
		return err
	}
	if active {
		if !present {
			return unsafePath
		}
		if _, err = m.launch("bootout", m.domain, m.plist); err != nil {
			return errors.New("could not stop the managed agent")
		}
		if !wait(35*time.Second, func() bool {
			if live, err := m.loaded(); live || err != nil {
				return false
			}
			f, err := os.Open(filepath.Join(m.home, ".pyramid-monitor"))
			if err != nil {
				return os.IsNotExist(err)
			}
			defer f.Close()
			return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil
		}) {
			return errors.New("service did not release the registry")
		}
	}
	if present {
		return os.Remove(m.plist)
	}
	return nil
}

func (m *manager) activate(s settings) error {
	dir := m.release(s.Current)
	if err := verify(dir, s.Current); err != nil {
		return err
	}
	if s.Enabled {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "monitord"), append([]string{"preflight"}, s.Args...)...)
		cmd.Env = []string{"HOME=" + m.home, "PATH=/usr/bin:/bin", "LANG=C"}
		if cmd.Run() != nil {
			return errors.New("registry rehearsal failed, check grants, disk space and database compatibility")
		}
	}
	if err := m.selectVersion(s.Current); err != nil {
		return err
	}
	if !s.Enabled {
		return nil
	}
	if err := atomicFile(m.plist, m.agentFor(s)); err != nil {
		return err
	}
	if _, err := m.launch("bootstrap", m.domain, m.plist); err != nil {
		return errors.New("could not start the managed agent")
	}
	// The first live reading includes two source sweeps under launchd's
	// background scheduling. Allow the bounded two-minute refresh plus
	// startup and one final health check.
	if !wait(135*time.Second, func() bool {
		active, err := m.loaded()
		return err == nil && active && m.reachable(s)
	}) {
		return errors.New("service failed its v1 snapshot check")
	}
	return nil
}
