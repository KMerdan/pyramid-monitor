//go:build qualification

package service

// QualificationQueue is the dispatch queue capacity in the measured build.
const QualificationQueue = queueSize

// QualificationPressure constrains all writers on one synthetic binding,
// including its three healthy readers. Only the fourth reader stops draining.
func (s *Server) QualificationPressure(id string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clients := s.grants[id].clients
	for c := range clients {
		if err := c.SetWriteBuffer(512); err != nil {
			return 0, err
		}
	}
	return len(clients), nil
}
