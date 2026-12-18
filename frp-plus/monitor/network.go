package monitor

import (
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

// acceptNetwork stores the egress addresses a node found for itself. They are
// shown to administrators only: they neither bind node identity nor turn an
// exit IP into an inbound FRP endpoint. An address report does not advance
// metricsAt or lastSeen.
func (s *Service) acceptNetwork(id string, c *websocket.Conn, snapshot shared.NetworkSnapshot) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.nodes[id]
	if n == nil || n.conn != c {
		return false
	}
	n.network = snapshot
	return true
}
