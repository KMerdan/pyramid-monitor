// Command monitor-junit analyzes explicit, complete reports for one CI project.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/KMerdan/pyramid-monitor/adapter/junit"
	"github.com/KMerdan/pyramid-monitor/engine"
	"github.com/KMerdan/pyramid-monitor/engine/ci"
)

const usage = "usage: monitor-junit WORKTREE AS_OF_UTC RUN ATTEMPT FINISHED_UTC FILE [RUN ATTEMPT FINISHED_UTC FILE ...]"

type diagnostic struct {
	Worktree string `json:"worktree_id"`
	Index    int    `json:"report_number"`
	Code     string `json:"reason"`
}
type output struct {
	Report      *ci.Report   `json:"report"`
	Diagnostics []diagnostic `json:"diagnostics"`
}

func importOne(history *ci.History, s ci.Scope, path string) error {
	if !s.Valid() {
		return ci.ErrInvalid
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ci.ErrInvalid
	}
	if info.Size() > junit.MaxBytes {
		return ci.ErrLimit
	}
	f, err := os.Open(path)
	if err != nil {
		return ci.ErrInvalid
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return ci.ErrInvalid
	}
	rows, err := junit.Read(f, s)
	if err != nil {
		return err
	}
	return history.Add(s, rows)
}

func run(args []string, out io.Writer) error {
	if len(args) < 6 || (len(args)-2)%4 != 0 || (len(args)-2)/4 > ci.MaxReports {
		return errors.New(usage)
	}
	worktree := args[0]
	h, err := ci.New(worktree)
	if err != nil {
		return err
	}
	now, err := time.Parse(time.RFC3339Nano, args[1])
	if err != nil || now.IsZero() || now.UTC().Year() >= 9999 || args[1][len(args[1])-1] != 'Z' {
		return ci.ErrInvalid
	}
	res := output{Diagnostics: []diagnostic{}}
	first := now
	for i := 2; i < len(args); i += 4 {
		at, err := time.Parse(time.RFC3339Nano, args[i+2])
		if err != nil || args[i+2][len(args[i+2])-1] != 'Z' {
			err = ci.ErrInvalid
		} else {
			err = importOne(h, ci.Scope{Worktree: worktree, Run: args[i], Attempt: args[i+1], At: at, ObservedAt: now}, args[i+3])
		}
		if err != nil {
			res.Diagnostics = append(res.Diagnostics, diagnostic{worktree, (i-2)/4 + 1, err.Error()})
		} else if at.Before(first) {
			first = at
		}
	}
	if len(res.Diagnostics) < (len(args)-2)/4 {
		report, err := h.Analyze(engine.Window{Zone: time.UTC, Start: first.Format(time.DateOnly), End: now.AddDate(0, 0, 1).Format(time.DateOnly), AsOf: now})
		if err != nil {
			return err
		}
		res.Report = &report
	}
	if err := json.NewEncoder(out).Encode(res); err != nil {
		return errors.New("cannot encode CI summary")
	}
	if len(res.Diagnostics) > 0 {
		return errors.New("one or more CI reports rejected")
	}
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
