//go:build qualification

package refresh

// QualificationStats exposes the pool high-water marks only to the opt-in replay.
func (h *Binding[T]) QualificationStats() Stats { return h.s.Stats() }
