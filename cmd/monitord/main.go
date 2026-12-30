// Command monitord checks the engine or manages the per-user service.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/KMerdan/pyramid-monitor/engine"
	"github.com/KMerdan/pyramid-monitor/internal/version"
)

const usage = `usage: monitord check
       monitord register -root ABSOLUTE_ROOT [-metadata NAME] [-plain]
       monitord serve -grant ID=ABSOLUTE_ROOT [-grant ID=ABSOLUTE_ROOT ...] [-revoke-on-hup]
                      [-runtime DIR -python FILE -checkpoints DIR [-receipts] [-activity DIR]] [-codex-home DIR]
           [-codex-sessions DIR] [-claude-projects DIR] [-opencode-db FILE]
       monitord preflight -grant ID=ABSOLUTE_ROOT [-grant ID=ABSOLUTE_ROOT ...]
       monitord revoke -worktree ID
       monitord delete -worktree ID`

func check() error {
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	event := engine.Observation{Source: "self", ID: "1", Type: "check", Time: clock}
	out, err := engine.Analyze(engine.Input{
		Schema: engine.InputSchema, WorktreeID: "self", Observations: []engine.Observation{event, event},
	}, engine.Window{Start: "2026-01-01", End: "2026-01-02", AsOf: clock, Zone: time.UTC})
	if err != nil {
		return err
	}
	if out.Schema != engine.ResultSchema || out.CountsByType["check"] != 1 || out.DuplicateCount != 1 {
		return errors.New("engine self-check failed")
	}
	return nil
}

func run(args []string, stdout io.Writer) error {
	if len(args) == 1 && args[0] == "--version" {
		_, err := fmt.Fprintln(stdout, version.String("monitord"))
		return err
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "serve" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		// A notice to a closed terminal must not end the service. Unlike an
		// ignored signal this is not passed on to child processes.
		signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
		return live(ctx, args, stdout)
	}
	if args[0] != "check" {
		return live(context.Background(), args, stdout)
	}
	if len(args) != 1 {
		return errors.New(usage)
	}
	if err := check(); err != nil {
		return err
	}
	_, err := fmt.Fprintln(stdout, "engine self-check passed", engine.InputSchema, engine.ResultSchema)
	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "monitord:", err)
		os.Exit(1)
	}
}
