package monitor

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

func freshNetwork(now time.Time) shared.NetworkSnapshot {
	ip, at := "8.8.8.8", now.UTC().Format(time.RFC3339Nano)
	return shared.NetworkSnapshot{IPv4: shared.AddressObservation{State: "fresh", Address: &ip, LastSuccessAt: &at, LastAttemptAt: &at, Source: "https"}, IPv6: shared.AddressObservation{State: "unavailable", Error: "request_failed", LastAttemptAt: &at}, RefreshSeconds: 1800}
}

func TestNetworkReportPrivateAndIndependentFreshness(t *testing.T) {
	s, token := testMonitor(t)
	c := dial(t, s, token)
	s.mu.Lock()
	seen := s.nodes["1"].lastSeen
	s.mu.Unlock()
	send(t, c, "network.addresses", "", freshNetwork(time.Now()))
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.nodes["1"].network != nil })
	s.mu.Lock()
	n := s.nodes["1"]
	if !n.metricsAt.IsZero() || !n.lastSeen.Equal(seen) {
		t.Error("network refreshed resource or session freshness")
	}
	s.mu.Unlock()
	row := s.adminSnapshot().Nodes[0]
	if row.Network == nil || row.Network.State != "ready" || *row.Network.IPv4.Address != "8.8.8.8" {
		t.Fatal("private network missing")
	}
	public, _ := json.Marshal(s.snapshot(time.Now()))
	if strings.Contains(string(public), "8.8.8.8") || strings.Contains(string(public), `"network"`) || strings.Contains(string(public), `"connection"`) {
		t.Error("public projection leaked addresses")
	}
	invalid := freshNetwork(time.Now())
	invalid.RefreshSeconds = 1
	send(t, c, "network.addresses", "", invalid)
	c.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := c.ReadMessage(); err == nil {
		t.Fatal("invalid address report accepted")
	}
}

func TestNetworkAdmissionAndExpiry(t *testing.T) {
	now := time.Now()
	c, other := &websocket.Conn{}, &websocket.Conn{}
	s := &Service{nodes: map[string]*node{"1": {conn: c}}}
	if s.acceptNetwork("1", other, now, freshNetwork(now)) {
		t.Fatal("replaced connection accepted")
	}
	if !s.acceptNetwork("1", c, now, freshNetwork(now)) {
		t.Fatal("owned report rejected")
	}
	if privateNetwork(s.nodes["1"], now.Add(time.Hour+time.Second)).IPv4.State != "stale" {
		t.Fatal("old address stayed fresh")
	}
	s.nodes["1"].conn = nil
	if privateNetwork(s.nodes["1"], now).State != "stale" {
		t.Fatal("offline address stayed ready")
	}
	if privateNetwork(&node{}, now).State != "unavailable" {
		t.Fatal("a node without a report must wait for one")
	}
}

func TestConnectionAddressTrustBoundary(t *testing.T) {
	for _, tt := range []struct {
		name, peer, xff, xreal string
		trusted                []string
		want, source           string
	}{
		{"direct spoof ignored", "8.8.4.4:1234", "1.1.1.1", "", nil, "8.8.4.4", "direct"},
		{"unconfigured proxy", "127.0.0.1:1234", "8.8.8.8", "", nil, "127.0.0.1", "direct"},
		{"trusted strips spoof", "127.0.0.1:1234", "1.1.1.1, 8.8.8.8", "", []string{"127.0.0.1/32"}, "8.8.8.8", "trusted_proxy"},
		{"trusted chain", "127.0.0.1:1234", "8.8.8.8, 10.0.0.2", "", []string{"127.0.0.1/32", "10.0.0.0/24"}, "8.8.8.8", "trusted_proxy"},
		{"real IP only", "127.0.0.1:1234", "", "2606:4700::1111", []string{"127.0.0.1/32"}, "2606:4700::1111", "trusted_proxy"},
		{"bad forwarded chain", "127.0.0.1:1234", "bad, 8.8.8.8", "", []string{"127.0.0.1/32"}, "127.0.0.1", "direct"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "http://localhost/", nil)
			req.RemoteAddr = tt.peer
			if tt.xff != "" {
				req.Header.Set("X-Forwarded-For", tt.xff)
			}
			if tt.xreal != "" {
				req.Header.Set("X-Real-IP", tt.xreal)
			}
			got := observedConnection(req, tt.trusted, time.Now())
			if got.Address == nil || *got.Address != tt.want || got.Source != tt.source {
				t.Fatal("unexpected trusted connection projection")
			}
		})
	}
}
