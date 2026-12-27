package protocol

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"
)

func frame(b []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...)
}

func TestInvalidFrames(t *testing.T) {
	for _, tc := range []struct {
		name string
		buf  []byte
		err  error
	}{
		{"clean end", nil, io.EOF},
		{"partial header", []byte{0, 0, 0}, io.ErrUnexpectedEOF},
		{"missing body", []byte{0, 0, 0, 1}, io.ErrUnexpectedEOF},
		{"truncated", []byte{0, 0, 0, 2, '{'}, io.ErrUnexpectedEOF},
		{"empty", frame(nil), ErrLength},
		{"too large", binary.BigEndian.AppendUint32(nil, MaxBody+1), ErrLength},
		{"overflow", []byte{255, 255, 255, 255}, ErrLength},
		{"malformed", frame([]byte("{")), ErrMessage},
		{"invalid UTF8", frame([]byte("{\"id\":\"\xff\"}")), ErrMessage},
		{"batch", frame([]byte("[{}]")), ErrMessage},
		{"extra", frame([]byte("{}{}")), ErrMessage},
		{"duplicate escaped key", frame([]byte("{\"id\":1,\"\\u0069d\":2}")), ErrMessage},
		{"nested duplicate", frame([]byte("{\"a\":[{\"x\":1,\"x\":2}]}")), ErrMessage},
		{"deep", frame([]byte("{\"a\":" + strings.Repeat("[", 32) + strings.Repeat("]", 32) + "}")), ErrMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if b, err := ReadFrame(bytes.NewReader(tc.buf)); !errors.Is(err, tc.err) || b != nil {
				t.Fatalf("received %d bytes and %v, want %v", len(b), err, tc.err)
			}
		})
	}
}

func TestMaximumAndRejectedWrite(t *testing.T) {
	limit := []byte("{" + strings.Repeat(" ", MaxBody-2) + "}")
	var buf bytes.Buffer
	for _, b := range [][]byte{nil, append(limit, ' '), []byte("true"), []byte("{\"n\":NaN}")} {
		if WriteFrame(&buf, b) == nil || buf.Len() != 0 {
			t.Fatal("sent invalid frame")
		}
	}
	if err := WriteFrame(&buf, limit); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadFrame(&buf); err != nil || !bytes.Equal(b, limit) {
		t.Fatal("maximum frame failed", err)
	}
}

type shortWriter struct{}

func (shortWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestShortWrite(t *testing.T) {
	if err := WriteFrame(failedWriter{}, []byte("{}")); err != io.ErrClosedPipe {
		t.Fatal(err)
	}
	if err := WriteFrame(shortWriter{}, []byte("{}")); err != io.ErrShortWrite {
		t.Fatal(err)
	}
}

func example(t *testing.T, name string) [][]byte {
	t.Helper()
	file, err := os.Open("v1/examples/" + name + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var rows [][]byte
	sc := bufio.NewScanner(file)
	for sc.Scan() {
		rows = append(rows, bytes.Clone(sc.Bytes()))
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("empty fixture")
	}
	return rows
}

func TestFragmentedAndCoalesced(t *testing.T) {
	for _, name := range []string{"orca", "recovery", "unsupported"} {
		t.Run(name, func(t *testing.T) {
			rows := example(t, name)
			var stream bytes.Buffer
			for _, row := range rows {
				if err := WriteFrame(&stream, row); err != nil {
					t.Fatal(err)
				}
			}
			for _, r := range []io.Reader{bytes.NewReader(stream.Bytes()), iotest.OneByteReader(bytes.NewReader(stream.Bytes()))} {
				for _, want := range rows {
					b, err := ReadFrame(r)
					if err != nil || !bytes.Equal(want, b) {
						t.Fatal("bad frame boundary", err)
					}
					var rpc struct{ JSONRPC string }
					if err := json.Unmarshal(b, &rpc); err != nil || rpc.JSONRPC != "2.0" {
						t.Fatal("bad RPC envelope", err)
					}
				}
				if _, err := ReadFrame(r); err != io.EOF {
					t.Fatal("trailing bytes", err)
				}
			}
		})
	}
}

// This small client independently checks the snapshot-to-subscribe handoff.
// The publisher adds one implementation between the snapshot and subscribe.
func TestOrcaConsumer(t *testing.T) {
	var cursor, handle string
	var seen []int
	var changed bool
	rows := example(t, "orca")
	for _, b := range rows {
		type scope struct {
			Worktree string `json:"worktree_id"`
			Handle   string `json:"subscription_id"`
			After    string
			Cursor   string
			Kind     string
			Metrics  map[string]struct{ Value *int }
		}
		var msg struct {
			Method         string
			Params, Result scope
		}
		if err := json.Unmarshal(b, &msg); err != nil {
			t.Fatal(err)
		}
		for _, s := range []scope{msg.Params, msg.Result} {
			if s.Worktree != "" && s.Worktree != "wt_alpha" {
				t.Fatal("foreign project")
			}
		}
		switch msg.Method {
		case "monitor.subscribe":
			if cursor == "" || msg.Params.After != cursor {
				t.Fatal("subscription gap")
			}
		case "monitor.changed":
			if handle == "" || msg.Params.Handle != handle || msg.Params.Cursor == cursor {
				t.Fatal("invalid change hint")
			}
			changed = true
		}
		r := msg.Result
		switch r.Kind {
		case "snapshot":
			if len(seen) > 0 && !changed {
				t.Fatal("no delivered notification")
			}
			cursor = r.Cursor
			n := r.Metrics["implemented"].Value
			if n == nil || r.Metrics["coverage"].Value != nil {
				t.Fatal("unknown and zero were conflated")
			}
			seen = append(seen, *n)
		case "subscribed":
			handle = r.Handle
		case "unsubscribed":
			handle = ""
		}
	}
	if len(seen) != 2 || seen[0] != 0 || seen[1] != 1 || cursor != "c1" || handle != "" {
		t.Fatalf("seen %v cursor %s handle %s", seen, cursor, handle)
	}
}

func TestIndependentCIReplay(t *testing.T) {
	type event struct {
		Source, ID, Type string
		Worktree         string `json:"worktree_id"`
		Pyramid          json.RawMessage
	}
	seen := map[[3]string]bool{}
	counts := map[string]int{}
	for _, raw := range example(t, "ci") {
		var e event
		if err := json.Unmarshal(raw, &e); err != nil || e.Pyramid != nil || e.Type != "ci.test.finished" {
			t.Fatal("non-CI input", err)
		}
		key := [3]string{e.Worktree, e.Source, e.ID}
		if !seen[key] {
			counts[e.Worktree]++
		}
		seen[key] = true
	}
	if len(counts) != 2 || counts["wt_alpha"] != 2 || counts["wt_beta"] != 1 {
		t.Fatal(counts)
	}
}
