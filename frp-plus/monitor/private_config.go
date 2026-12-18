package monitor

import (
	"context"
	"time"
)

// Caller holds configMu. An unchanged credential preserves the latest snapshot;
// token rotation clears it and closes every socket, including pending hellos.
func (s *Service) applyCredentials(creds []credential) {
	s.mu.Lock()
	next := make(map[string]*node, len(creds))
	for _, c := range creds {
		n := s.nodes[c.AgentID]
		if n == nil || n.credential.TokenSHA256 != c.TokenSHA256 {
			n = &node{}
		}
		n.credential = c
		next[c.AgentID] = n
	}
	for conn, grant := range s.connections {
		if n := next[grant.AgentID]; n == nil || n.credential.TokenSHA256 != grant.TokenSHA256 {
			_ = conn.Close()
		}
	}
	s.nodes = next
	s.mu.Unlock()
	s.credentialError.Store(false)
	s.invalidateAdminSnapshot()
	// Remove stale cached public rows immediately when authorization is revoked.
	s.publishSnapshot(time.Now())
}
func (s *Service) configLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.refreshConfiguration()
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
		s.invalidateAdminSnapshot()
	}
}
