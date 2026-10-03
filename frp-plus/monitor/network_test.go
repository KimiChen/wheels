package monitor

import (
	"encoding/json"
	"net/http"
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

func dialNetwork(t *testing.T, s *Service, token, session string) *websocket.Conn {
	t.Helper()
	c, response, err := websocket.DefaultDialer.Dial("ws://"+s.Address()+"/agent/v1/ws", http.Header{"Authorization": []string{"Bearer " + token}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if !strings.Contains(response.Header.Get(shared.CapabilitiesHeader), shared.NetworkCapability) {
		t.Fatal("network not advertised")
	}
	h := fixture(t, "hello").Hello
	h.SessionID = session
	h.Capabilities = []string{"metrics.v1", "frp.v1", shared.NetworkCapability}
	send(t, c, "hello", "network-hello", h)
	var answer struct {
		Result shared.HelloResult `json:"result"`
	}
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err = c.ReadJSON(&answer); err != nil || !hasCapability(answer.Result.Capabilities, shared.NetworkCapability) {
		t.Fatal("network negotiation failed", err)
	}
	return c
}

func TestNetworkReportPrivateAndIndependentFreshness(t *testing.T) {
	s, token := testMonitor(t)
	c := dialNetwork(t, s, token, "network-session")
	s.mu.Lock()
	seen := s.nodes["1"].lastSeen
	s.mu.Unlock()
	r := shared.NetworkReport{Meta: shared.Meta{Schema: 1, SessionID: "network-session", Sequence: 2, CollectedAt: time.Now().UTC().Format(time.RFC3339Nano)}, Snapshot: freshNetwork(time.Now())}
	send(t, c, "network.addresses", "", r)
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
	*row.Network.IPv4.Address = "1.1.1.1"
	s.mu.Lock()
	if *n.network.IPv4.Address != "8.8.8.8" {
		t.Error("admin projection aliases live snapshot")
	}
	s.mu.Unlock()
	public, _ := json.Marshal(s.snapshot(time.Now()))
	if strings.Contains(string(public), "8.8.8.8") || strings.Contains(string(public), `"network"`) || strings.Contains(string(public), `"connection"`) {
		t.Error("public projection leaked addresses")
	}
	metrics := fixture(t, "report-first").Report
	metrics.SessionID, metrics.Sequence = "network-session", 3
	send(t, c, "report", "", metrics)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return n.sequence == 3 })
	r.Sequence = 3
	send(t, c, "network.addresses", "", r)
	if _, _, err := c.ReadMessage(); err == nil {
		t.Fatal("duplicate shared sequence accepted")
	}
}

func TestNetworkAdmissionAndExpiry(t *testing.T) {
	now := time.Now()
	c, other := &websocket.Conn{}, &websocket.Conn{}
	s := &Service{nodes: map[string]*node{"1": {conn: c, networkEnabled: true, sessionID: "owned", sequence: 1}}}
	r := shared.NetworkReport{Meta: shared.Meta{Schema: 1, SessionID: "owned", Sequence: 2, CollectedAt: now.UTC().Format(time.RFC3339Nano)}, Snapshot: freshNetwork(now)}
	if s.acceptNetwork("1", other, now, r) {
		t.Fatal("replaced connection accepted")
	}
	r.SessionID = "old"
	if s.acceptNetwork("1", c, now, r) {
		t.Fatal("old session accepted")
	}
	r.SessionID = "owned"
	s.nodes["1"].networkEnabled = false
	if s.acceptNetwork("1", c, now, r) {
		t.Fatal("unnegotiated address accepted")
	}
	s.nodes["1"].networkEnabled = true
	if !s.acceptNetwork("1", c, now, r) {
		t.Fatal("owned report rejected")
	}
	if privateNetwork(s.nodes["1"], now.Add(time.Hour+time.Second)).IPv4.State != "stale" {
		t.Fatal("old address stayed fresh")
	}
	s.nodes["1"].conn = nil
	if privateNetwork(s.nodes["1"], now).State != "stale" {
		t.Fatal("offline address stayed ready")
	}
	old := &node{}
	if privateNetwork(old, now).State != "unsupported" {
		t.Fatal("legacy node incorrectly supported")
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
