package monitor

import (
	"context"
	"time"
)

func (s *Service) configLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for tick := 1; ; tick++ {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.refreshConfiguration()
			if tick%30 == 0 {
				_ = s.control.PruneEvents(s.ctx)
			}
		}
	}
}

// The database read and its publication share configMu with management
// writes. A refresh therefore never holds a read older than a committed write,
// and cannot restore a revoked credential.
func (s *Service) refreshConfiguration() {
	s.reloadAdmin()
	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.reloadCredentials()
}
func (s *Service) reloadCredentials() {
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	if s.refreshNodes(ctx) != nil {
		s.credentialError.Store(true)
	}
}
