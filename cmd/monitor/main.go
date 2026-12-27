// Command monitor analyzes offline fixtures or reads a scoped local stream.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/KMerdan/pyramid-monitor/engine"
	"github.com/KMerdan/pyramid-monitor/internal/offline"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/version"
)

const usage = `usage: monitor analyze -input FILE|- -as-of UTC_TIMESTAMP -zone IANA_ZONE -start YYYY-MM-DD -end YYYY-MM-DD
       monitor snapshot -worktree ID
       monitor watch -worktree ID
       ` + reportUsage

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 1 && args[0] == "--version" {
		_, err := fmt.Fprintln(stdout, version.String("monitor"))
		return err
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}
	if len(args) != 0 && args[0] == "report" {
		return report(args[1:], stdin, stdout)
	}
	if len(args) != 0 && (args[0] == "snapshot" || args[0] == "watch") {
		if len(args) != 3 || args[1] != "-worktree" {
			return errors.New(usage)
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return errors.New("private service directory unavailable")
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		err = service.Consume(ctx, home, args[2], args[0] == "watch", stdout)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	if len(args) == 0 || args[0] != "analyze" {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("analyze", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("input", "", "fixture path or - for stdin")
	asOf := flags.String("as-of", "", "fixed UTC clock")
	zone := flags.String("zone", "", "IANA time zone")
	var window engine.Window
	flags.StringVar(&window.Start, "start", "", "first local date")
	flags.StringVar(&window.End, "end", "", "exclusive local end date")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 || *path == "" {
		return errors.New(usage)
	}
	var err error
	window.AsOf, err = offline.Timestamp(*asOf)
	if err != nil {
		return fmt.Errorf("-as-of: %w", err)
	}
	window.Zone, err = time.LoadLocation(*zone)
	if err != nil || *zone == "" || *zone == "Local" {
		return errors.New("-zone: expected an explicit IANA zone or UTC")
	}
	if *path != "-" {
		f, err := os.Open(*path)
		if err != nil {
			return errors.New("-input: cannot open fixture, check path and permissions")
		}
		defer f.Close()
		stdin = f
	}
	input, err := offline.Decode(stdin)
	if err != nil {
		return fmt.Errorf("-input: %w", err)
	}
	result, err := engine.Analyze(input, window)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "monitor:", err)
		os.Exit(1)
	}
}
