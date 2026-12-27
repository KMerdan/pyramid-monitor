// Package offline decodes the bounded, normalized fixture format.
// External project records and client protocol messages use other adapters.
package offline

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/KMerdan/pyramid-monitor/engine"
)

const maxBytes = 1 << 20

var stamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$`)

func Timestamp(value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || !stamp.MatchString(value) || t.IsZero() {
		return time.Time{}, errors.New("expected a UTC RFC3339 timestamp ending in Z")
	}
	return t, nil
}

// object walks a previously syntax-checked JSON value. Parsing each key once
// avoids silently replacing a binding or an event ID with a later field.
func object(raw []byte, required map[string]any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return errors.New("expected a JSON object")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return errors.New("invalid field")
		}
		name, ok := key.(string)
		if !ok || required[name] == nil {
			return errors.New("unexpected or repeated field")
		}
		if err := d.Decode(required[name]); err != nil {
			return fmt.Errorf("invalid %s value", name)
		}
		delete(required, name)
	}
	if len(required) > 0 {
		return fmt.Errorf("missing %s", slices.Sorted(maps.Keys(required))[0])
	}
	return nil
}

func Decode(r io.Reader) (engine.Input, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return engine.Input{}, errors.New("could not read input")
	}
	if len(raw) > maxBytes {
		return engine.Input{}, errors.New("input exceeds 1 MiB")
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return engine.Input{}, errors.New("expected one UTF-8 JSON document")
	}
	var in engine.Input
	var rows []json.RawMessage
	if err := object(raw, map[string]any{
		"schema": &in.Schema, "worktree_id": &in.WorktreeID, "observations": &rows,
	}); err != nil {
		return engine.Input{}, err
	}
	if rows == nil {
		return engine.Input{}, errors.New("observations must be an array")
	}
	in.Observations = make([]engine.Observation, len(rows))
	for i, row := range rows {
		e := &in.Observations[i]
		var at string
		err := object(row, map[string]any{
			"source": &e.Source, "id": &e.ID, "type": &e.Type, "time": &at,
		})
		if err != nil {
			return engine.Input{}, fmt.Errorf("observations[%d]: %w", i, err)
		}
		e.Time, err = Timestamp(at)
		if err != nil {
			return engine.Input{}, fmt.Errorf("observations[%d].time: %w", i, err)
		}
	}
	return in, nil
}
