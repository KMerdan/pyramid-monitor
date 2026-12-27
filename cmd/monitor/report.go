package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/KMerdan/pyramid-monitor/internal/offline"
	"github.com/KMerdan/pyramid-monitor/internal/service"
	"github.com/KMerdan/pyramid-monitor/internal/weekly"
)

const reportUsage = "monitor report -worktree ID -as-of UTC_TIMESTAMP -zone IANA_ZONE [-start YYYY-MM-DD [-end YYYY-MM-DD]] [-input FILE|-] [-format json|markdown|both]"

// Default to the last complete local Monday-to-Monday week. Date arithmetic
// preserves local midnight across daylight saving transitions.
func dates(w service.Window, at time.Time) (service.Window, bool) {
	if w.Start == "" && w.End != "" || w.TimeZone == "" || w.TimeZone == "Local" {
		return w, false
	}
	loc, err := time.LoadLocation(w.TimeZone)
	if err != nil {
		return w, false
	}
	if w.Start == "" {
		now := at.In(loc)
		offset := (int(now.Weekday()) + 6) % 7
		w.Start = now.AddDate(0, 0, -offset-7).Format(time.DateOnly)
	}
	if w.End == "" {
		first, err := time.ParseInLocation(time.DateOnly, w.Start, loc)
		if err != nil {
			return w, false
		}
		w.End = first.AddDate(0, 0, 7).Format(time.DateOnly)
	}
	_, _, ok := w.Bounds()
	return w, ok
}

func report(args []string, stdin io.Reader, stdout io.Writer) error {
	flags := flag.NewFlagSet("report", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var id string
	flags.Func("worktree", "one approved registration", func(value string) error {
		if id != "" || value == "" {
			return errors.New("select one worktree")
		}
		id = value
		return nil
	})
	cutoff := flags.String("as-of", "", "fixed UTC observation cutoff")
	format := flags.String("format", "json", "json, markdown or both")
	input := flags.String("input", "", "private replay file or - for stdin")
	var w service.Window
	flags.StringVar(&w.TimeZone, "zone", "", "IANA zone")
	flags.StringVar(&w.Start, "start", "", "first local date")
	flags.StringVar(&w.End, "end", "", "exclusive local end date")
	if flags.Parse(args) != nil || flags.NArg() != 0 || id == "" ||
		*format != "json" && *format != "markdown" && *format != "both" {
		return errors.New(reportUsage)
	}
	at, err := offline.Timestamp(*cutoff)
	if err != nil {
		return err
	}
	w, ok := dates(w, at)
	if !ok {
		return errors.New("expected an explicit time zone and valid calendar dates")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var s service.Snapshot
	if *input == "" {
		home, e := os.UserHomeDir()
		if e != nil {
			return errors.New("private service directory unavailable")
		}
		s, err = service.RequestReport(ctx, home, id, at, w)
	} else {
		if *input != "-" {
			f, e := os.Open(*input)
			if e != nil {
				return errors.New("could not open report input")
			}
			defer f.Close()
			if info, e := f.Stat(); e != nil || !info.Mode().IsRegular() {
				return errors.New("expected a regular report input file")
			}
			stdin = f
		}
		p, e := weekly.Decode(stdin, id)
		if e != nil {
			return e
		}
		s, err = p.Analyze(ctx, at, w)
	}
	if err != nil {
		return err
	}
	return weekly.Write(stdout, *format, w, s)
}
