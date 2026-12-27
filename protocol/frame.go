// Package protocol frames one local JSON-RPC 2.0 object per message.
// Framing is independent of version negotiation, method validation and access control.
package protocol

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

const MaxBody = 256 << 10

var (
	ErrLength  = errors.New("frame length outside 1..262144")
	ErrMessage = errors.New("expected a single UTF-8 JSON object with unique keys")
)

// ReadFrame reads exactly one frame. Close the connection on any size or I/O
// error. ErrMessage consumes a complete frame, so a peer can send a parse error.
func ReadFrame(r io.Reader) (json.RawMessage, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > MaxBody {
		return nil, ErrLength
	}
	b := make([]byte, size)
	if _, err := io.ReadFull(r, b); err != nil {
		if err == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	if !validObject(b) {
		return nil, ErrMessage
	}
	return b, nil
}

// WriteFrame validates before writing any bytes. Serialize calls per connection.
func WriteFrame(w io.Writer, b json.RawMessage) error {
	if len(b) == 0 || len(b) > MaxBody {
		return ErrLength
	}
	if !validObject(b) {
		return ErrMessage
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(b)))
	for _, part := range [][]byte{header[:], b} {
		n, err := w.Write(part)
		if err != nil {
			return err
		}
		if n != len(part) {
			return io.ErrShortWrite
		}
	}
	return nil
}

func validObject(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	first, err := d.Token()
	if err != nil || first != json.Delim('{') || !container(d, '{', 1) {
		return false
	}
	_, err = d.Token()
	return err == io.EOF
}

// Reject duplicate object keys before encoding/json can silently overwrite them.
func container(d *json.Decoder, open json.Delim, depth int) bool {
	if depth > 32 {
		return false
	}
	keys := make(map[string]struct{})
	for d.More() {
		if open == '{' {
			t, err := d.Token()
			key, ok := t.(string)
			if _, exists := keys[key]; err != nil || !ok || exists {
				return false
			}
			keys[key] = struct{}{}
		}
		value, err := d.Token()
		if err != nil {
			return false
		}
		if nested, ok := value.(json.Delim); ok && !container(d, nested, depth+1) {
			return false
		}
	}
	end, err := d.Token()
	return err == nil && ((open == '{' && end == json.Delim('}')) ||
		(open == '[' && end == json.Delim(']')))
}
