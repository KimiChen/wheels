package monitor

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

// These observations are administrative only; they neither bind node identity
// nor turn an exit IP into an inbound FRP endpoint.
type connectionAddress struct {
	Address    *string    `json:"address"`
	Source     string     `json:"source"`
	ObservedAt *time.Time `json:"observed_at"`
}

type adminNetwork struct {
	State          string                    `json:"state"`
	IPv4           shared.AddressObservation `json:"ipv4"`
	IPv6           shared.AddressObservation `json:"ipv6"`
	RefreshSeconds uint32                    `json:"refresh_seconds"`
	Connection     connectionAddress         `json:"connection"`
}

func observedConnection(r *http.Request, trusted []string, now time.Time) connectionAddress {
	out := connectionAddress{Source: "unavailable"}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || peer.Zone() != "" {
		return out
	}
	peer = peer.Unmap()
	value := peer.String()
	at := now.UTC()
	out = connectionAddress{Address: &value, Source: "direct", ObservedAt: &at}
	isTrusted := func(ip netip.Addr) bool {
		for _, cidr := range trusted {
			p, err := netip.ParsePrefix(cidr)
			if err == nil && p.Contains(ip) {
				return true
			}
		}
		return false
	}
	if !isTrusted(peer) {
		return out
	}
	var chain []string
	values := r.Header.Values("X-Forwarded-For")
	if len(values) > 1 {
		return out
	}
	if len(values) == 1 {
		if len(values[0]) > 2048 {
			return out
		}
		chain = strings.Split(values[0], ",")
	} else {
		values = r.Header.Values("X-Real-IP")
		if len(values) != 1 {
			return out
		}
		chain = []string{values[0]}
	}
	if len(chain) == 0 || len(chain) > 16 {
		return out
	}
	addresses := make([]netip.Addr, len(chain))
	for i, item := range chain {
		p, err := netip.ParseAddr(strings.TrimSpace(item))
		if err != nil || p.Zone() != "" {
			return out
		}
		addresses[i] = p.Unmap()
	}
	current := peer
	for i := len(addresses) - 1; i >= 0 && isTrusted(current); i-- {
		current = addresses[i]
	}
	value = current.String()
	out.Address, out.Source = &value, "trusted_proxy"
	return out
}

func (s *Service) acceptNetwork(id string, c *websocket.Conn, now time.Time, report shared.NetworkReport) bool {
	if report.Validate() != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.nodes[id]
	if n == nil || n.conn != c || !n.networkEnabled || report.SessionID != n.sessionID || report.Sequence <= n.sequence {
		return false
	}
	n.sequence = report.Sequence
	snapshot := cloneNetwork(report.Snapshot)
	n.network, n.networkAt = &snapshot, now
	// In particular, metricsAt and lastSeen do not advance on address reports.
	return true
}

func cloneObservation(a shared.AddressObservation) shared.AddressObservation {
	copyText := func(value *string) *string {
		if value == nil {
			return nil
		}
		out := *value
		return &out
	}
	a.Address, a.LastSuccessAt, a.LastAttemptAt = copyText(a.Address), copyText(a.LastSuccessAt), copyText(a.LastAttemptAt)
	return a
}

func cloneNetwork(s shared.NetworkSnapshot) shared.NetworkSnapshot {
	s.IPv4, s.IPv6 = cloneObservation(s.IPv4), cloneObservation(s.IPv6)
	return s
}

func privateNetwork(n *node, now time.Time) *adminNetwork {
	out := &adminNetwork{State: "unsupported", IPv4: shared.AddressObservation{State: "unavailable"}, IPv6: shared.AddressObservation{State: "unavailable"}, RefreshSeconds: 1800, Connection: n.connection}
	if out.Connection.Address != nil {
		value := *out.Connection.Address
		out.Connection.Address = &value
	}
	if out.Connection.ObservedAt != nil {
		value := *out.Connection.ObservedAt
		out.Connection.ObservedAt = &value
	}
	if !n.networkEnabled {
		return out
	}
	out.State = "unavailable"
	if n.network == nil {
		return out
	}
	value := cloneNetwork(*n.network)
	out.IPv4, out.IPv6, out.RefreshSeconds, out.State = value.IPv4, value.IPv6, value.RefreshSeconds, "ready"
	maxAge := 2 * time.Duration(value.RefreshSeconds) * time.Second
	if n.conn == nil || now.Sub(n.networkAt) > maxAge {
		out.State = "stale"
	}
	for _, address := range []*shared.AddressObservation{&out.IPv4, &out.IPv6} {
		if address.State != "fresh" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, *address.LastSuccessAt)
		if err != nil || now.Sub(at) > maxAge || at.After(now.Add(time.Minute)) || out.State == "stale" {
			address.State = "stale"
		}
	}
	return out
}
