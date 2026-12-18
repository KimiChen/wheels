package monitor

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

var testEgress = shared.NetworkSnapshot{IPv4: "8.8.8.8", IPv6: "2606:4700:4700::1111"}

func TestEgressReportIsPrivateAndLeavesFreshnessAlone(t *testing.T) {
	s, token := testMonitor(t)
	c := dial(t, s, token)
	s.mu.Lock()
	seen := s.nodes["1"].lastSeen
	s.mu.Unlock()
	send(t, c, "network.addresses", "", testEgress)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.nodes["1"].network == testEgress })
	s.mu.Lock()
	n := s.nodes["1"]
	if !n.metricsAt.IsZero() || !n.lastSeen.Equal(seen) {
		t.Error("an address report refreshed resource or session freshness")
	}
	s.mu.Unlock()
	if row := s.adminSnapshot().Nodes[0]; row.Network != testEgress {
		t.Fatal("the administrator does not see the reported egress")
	}
	public, _ := json.Marshal(s.snapshot(time.Now()))
	if strings.Contains(string(public), "8.8.8.8") || strings.Contains(string(public), "2606:4700") || strings.Contains(string(public), `"network"`) {
		t.Error("public projection leaked addresses")
	}
	send(t, c, "network.addresses", "", shared.NetworkSnapshot{IPv4: "10.0.0.1"})
	c.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := c.ReadMessage(); err == nil {
		t.Fatal("a private address was accepted as egress")
	}
	// The address stays visible while the node is offline and is cleared by
	// its next session, which reports the current one itself.
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.nodes["1"].conn == nil })
	if row := s.adminSnapshot().Nodes[0]; row.Network != testEgress {
		t.Fatal("an offline node lost its last egress")
	}
	dial(t, s, token)
	if row := s.adminSnapshot().Nodes[0]; row.Network != (shared.NetworkSnapshot{}) {
		t.Fatal("a new session kept the previous session's egress")
	}
}

func TestEgressReportBelongsToCurrentConnection(t *testing.T) {
	c, other := &websocket.Conn{}, &websocket.Conn{}
	s := &Service{nodes: map[string]*node{"1": {conn: c}}}
	if s.acceptNetwork("1", other, testEgress) || s.acceptNetwork("2", c, testEgress) {
		t.Fatal("a replaced connection or unknown node was accepted")
	}
	if !s.acceptNetwork("1", c, testEgress) || s.nodes["1"].network != testEgress {
		t.Fatal("the current connection's report was rejected")
	}
}
