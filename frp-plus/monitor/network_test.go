package monitor

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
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

// Every kind of frame belongs to the connection that currently serves the node.
func TestFramesBelongToTheCurrentConnection(t *testing.T) {
	metrics := fixture(t, "report-first").Report.Metrics
	frames := map[string]*shared.Frame{
		"address": {Network: &testEgress},
		"report":  {Report: &shared.Report{Metrics: metrics}},
		"tunnels": {FRP: &shared.FRPStatus{}},
	}
	db, err := control.Open(control.Config{Path: filepath.Join(t.TempDir(), "private", "control.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for name, frame := range frames {
		c, other := &websocket.Conn{}, &websocket.Conn{}
		config := &control.Node{ID: "1"}
		n := &node{config: config, conn: c}
		s := &Service{nodes: map[string]*node{"1": n}, control: db}
		untouched := func() bool {
			return n.network == (shared.NetworkSnapshot{}) && n.tunnels.status == nil && n.metrics == nil && n.lastSeen.IsZero()
		}
		// A newer session took over.
		if s.accept(n, other, time.Now(), frame) || !untouched() {
			t.Fatalf("%s: a replaced connection was accepted", name)
		}
		// The token was rotated: the node starts over as a new object.
		s.nodes["1"] = &node{config: config}
		if s.accept(n, c, time.Now(), frame) || !untouched() {
			t.Fatalf("%s: a session under a rotated token was accepted", name)
		}
		// The node was removed.
		delete(s.nodes, "1")
		if s.accept(n, c, time.Now(), frame) || !untouched() {
			t.Fatalf("%s: a removed node was accepted", name)
		}
		s.nodes["1"] = n
		if !s.accept(n, c, time.Now(), frame) || untouched() {
			t.Fatalf("%s: the current connection was rejected", name)
		}
	}
}
