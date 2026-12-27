package store

import "encoding/json"

// ValidateObservation applies the same scope and v1 checks to a read-only
// replay as Commit. The fingerprint excludes mutable observation metadata.
func ValidateObservation(raw json.RawMessage, binding, source string) ([32]byte, error) {
	if !keyPattern.MatchString(binding) || !keyPattern.MatchString(source) {
		return [32]byte{}, ErrBatch
	}
	event, ok := decode(raw, binding, source)
	if !ok {
		return [32]byte{}, ErrBatch
	}
	return event.immutable, nil
}
