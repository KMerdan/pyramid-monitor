// Command monitord exposes the service startup self-check. Long-running
// registration, scheduling and transport belong to the service milestones.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/KMerdan/pyramid-monitor/engine"
)

const usage = "usage: monitord check"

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
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}
	if len(args) != 1 || args[0] != "check" {
		return errors.New("service mode is unavailable in this build\n" + usage)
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
