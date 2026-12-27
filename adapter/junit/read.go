// Package junit reads bounded JUnit XML and emits only v1 case observations.
package junit

import (
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/KMerdan/pyramid-monitor/engine/ci"
)

const MaxBytes = 4 << 20

// encoding/xml treats the declaration as a processing instruction and
// accepts arbitrary text after the target. Check the entire supported form.
const (
	space = `[ \t\r\n]`
	eq    = space + `*=` + space + `*`
)

var (
	declaration = regexp.MustCompile(`^version` + eq + `("1\.0"|'1\.0')` +
		`(` + space + `+encoding` + eq + `(?i:"utf-8"|'utf-8'))?` +
		`(` + space + `+standalone` + eq + `("(yes|no)"|'(yes|no)'))?` + space + `*$`)
	errDeclaration = fmt.Errorf("%w: unsupported XML declaration", ci.ErrInvalid)
	errOutcome     = fmt.Errorf("%w: unsupported or conflicting test outcome", ci.ErrInvalid)
)

type frame struct {
	kind, name, class, outcome string
	start                      int
	expected                   map[string]int
}

// Keep failures and errors distinct until declared suite counts are checked.
// "run" and "completed" describe execution and can accompany a failure.
func (f *frame) mark(raw string) error {
	switch raw {
	case "run", "completed":
		return nil
	case "notrun", "disabled", "suppressed":
		raw = "skipped"
	case "failed":
		raw = "failure"
	case "passed", "skipped", "failure", "error":
	default:
		return errOutcome
	}
	if f.outcome != "" && f.outcome != raw {
		return errOutcome
	}
	f.outcome = raw
	return nil
}

func element(token xml.StartElement, parent string, start int) (frame, error) {
	f := frame{kind: token.Name.Local, start: start}
	if token.Name.Space != "" || len(token.Attr) > 64 {
		return f, ci.ErrInvalid
	}
	attrs := map[string]string{}
	for _, a := range token.Attr {
		if a.Name.Space != "" || len(a.Value) > 4096 {
			return f, ci.ErrInvalid
		}
		if _, exists := attrs[a.Name.Local]; exists {
			return f, ci.ErrInvalid
		}
		attrs[a.Name.Local] = a.Value
	}
	f.name = attrs["name"]
	switch f.kind {
	case "testsuites", "testsuite":
		if parent != "" && parent != "testsuites" && (parent != "testsuite" || f.kind != "testsuite") {
			return f, ci.ErrInvalid
		}
		f.expected = map[string]int{}
		for _, k := range []string{"tests", "failures", "errors", "skipped"} {
			if raw, ok := attrs[k]; ok {
				n, e := strconv.Atoi(raw)
				if e != nil || n < 0 || n > ci.MaxCases {
					return f, ci.ErrInvalid
				}
				f.expected[k] = n
			}
		}
	case "testcase":
		if parent != "testsuite" || strings.TrimSpace(f.name) == "" {
			return f, ci.ErrInvalid
		}
		f.class = attrs["classname"]
		for _, key := range []string{"status", "result", "outcome"} {
			if value, ok := attrs[key]; ok {
				if err := f.mark(value); err != nil {
					return f, err
				}
			}
		}
	case "error", "failure", "skipped":
		if parent != "testcase" {
			return f, ci.ErrInvalid
		}
	case "properties", "system-err", "system-out":
		if parent != "testsuite" && parent != "testcase" && parent != "testsuites" {
			return f, ci.ErrInvalid
		}
	case "property":
		if parent != "properties" {
			return f, ci.ErrInvalid
		}
	default:
		return f, ci.ErrInvalid
	}
	return f, nil
}

// Read never forwards parser errors, suite names or diagnostic bodies. A malformed
// suffix invalidates the entire result, including earlier complete testcases.
func Read(input io.Reader, s ci.Scope) ([]ci.Observation, error) {
	if input == nil || !s.Valid() {
		return nil, ci.ErrInvalid
	}
	bounded := &io.LimitedReader{R: input, N: MaxBytes + 1}
	d := xml.NewDecoder(bounded)
	stack := []frame{}
	rows := []ci.Observation{}
	results := []string{}
	seen := map[string]bool{}
	root := false
	for tokens := 0; ; tokens++ {
		t, err := d.Token()
		if bounded.N == 0 || tokens > 250000 {
			return nil, ci.ErrLimit
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, ci.ErrInvalid
		}
		n := len(stack)
		parent := ""
		if n > 0 {
			parent = stack[n-1].kind
		}
		switch t := t.(type) {
		case xml.Directive:
			return nil, ci.ErrInvalid
		case xml.ProcInst:
			if tokens > 0 || t.Target != "xml" || !declaration.Match(t.Inst) {
				return nil, errDeclaration
			}
		case xml.StartElement:
			if n >= 24 {
				return nil, ci.ErrLimit
			}
			if n == 0 && root {
				return nil, ci.ErrInvalid
			}
			root = true
			f, e := element(t, parent, len(rows))
			if e != nil {
				return nil, e
			}
			if f.kind == "failure" || f.kind == "error" || f.kind == "skipped" {
				if err := stack[n-1].mark(f.kind); err != nil {
					return nil, err
				}
			}
			stack = append(stack, f)
		case xml.CharData:
			if (parent == "" || parent == "testsuite" || parent == "testsuites" || parent == "testcase") && len(strings.TrimSpace(string(t))) > 0 {
				return nil, ci.ErrInvalid
			}
		case xml.EndElement:
			f := stack[n-1]
			stack = stack[:n-1]
			switch f.kind {
			case "testcase":
				if len(rows) >= ci.MaxCases {
					return nil, ci.ErrLimit
				}
				var path []string
				for _, ancestor := range stack {
					path = append(path, ancestor.name)
				}
				outcome := "passed"
				if f.outcome == "failure" || f.outcome == "error" {
					outcome = "failed"
				} else if f.outcome == "skipped" {
					outcome = "skipped"
				}
				row := s.Case(append(path, f.class, f.name), outcome)
				if seen[row.ID] {
					return nil, ci.ErrConflict
				}
				seen[row.ID] = true
				rows = append(rows, row)
				results = append(results, f.outcome)
			case "testsuite", "testsuites":
				actual := map[string]int{"tests": len(rows) - f.start}
				for _, x := range results[f.start:] {
					switch x {
					case "failure":
						actual["failures"]++
					case "error":
						actual["errors"]++
					case "skipped":
						actual["skipped"]++
					}
				}
				for name, want := range f.expected {
					if actual[name] != want {
						return nil, ci.ErrInvalid
					}
				}
			}
		}
	}
	if !root || len(stack) != 0 {
		return nil, ci.ErrInvalid
	}
	return rows, nil
}
