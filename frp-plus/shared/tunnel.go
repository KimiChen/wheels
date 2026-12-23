package shared

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxTunnels bounds the tunnels of one node. A node with more reports the
	// first ones by name and how many it left out.
	MaxTunnels = 256
	// MaxTunnelName and MaxTunnelText are byte lengths.
	MaxTunnelName = 256
	MaxTunnelText = 512
)

// The states of a tunnel, as the frpc of its node sees it.
const (
	TunnelRunning   = "running"   // accepted by the frps
	TunnelStarting  = "starting"  // waiting for the answer of the frps
	TunnelFailed    = "failed"    // refused by the frps or by its own settings
	TunnelUnhealthy = "unhealthy" // withdrawn, its local health check fails
	TunnelStopped   = "stopped"   // frpc is not signed in to an frps
)

// FRPStatus is what a node tells about its frpc. It is private: only
// administrators see it. It holds no credential, no local address and no
// visitor.
type FRPStatus struct {
	// ConnectedAtMS is when frpc signed in to its frps, 0 while it is not.
	ConnectedAtMS int64 `json:"connected_at_ms"`
	// Omitted counts the tunnels that did not fit into the message.
	Omitted int      `json:"omitted,omitempty"`
	Tunnels []Tunnel `json:"tunnels"`
}

// Tunnel is one proxy of the node's frpc.
type Tunnel struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	State string `json:"state"`
	// Error is the reason frps or frpc gave for a failed tunnel.
	Error string `json:"error,omitempty"`
	// RemoteAddr is the entry in the notation of frps: ":6000" for a port on
	// the frps itself, or the domains of an HTTP tunnel.
	RemoteAddr string `json:"remote_addr,omitempty"`
	// Connections is nil where the protocol has none to count, as for UDP.
	Connections *uint64 `json:"connections"`
	// RXBytes counts payload that arrived from the frps, TXBytes payload sent
	// back. Both start at zero with the agent process and only grow.
	RXBytes uint64 `json:"rx_bytes"`
	TXBytes uint64 `json:"tx_bytes"`
}

// ValidTunnelName tells whether a tunnel can be reported and asked for. frpc
// lets its owner choose any name.
func ValidTunnelName(name string) bool { return printable(name, MaxTunnelName, false) }

// Printable cuts a text from FRP down to what a report may hold: valid UTF-8,
// no control characters, at most max bytes.
func Printable(text string, max int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, "?"))
	if len(text) <= max {
		return text
	}
	for max > 0 && !utf8.RuneStart(text[max]) {
		max--
	}
	return text[:max]
}

func printable(text string, max int, empty bool) bool {
	return (empty || text != "") && len(text) <= max && utf8.ValidString(text) && !strings.ContainsFunc(text, unicode.IsControl)
}

func (s FRPStatus) Validate() error {
	if s.ConnectedAtMS < 0 || s.Omitted < 0 || len(s.Tunnels) > MaxTunnels {
		return errors.New("invalid frpc status")
	}
	seen := make(map[string]bool, len(s.Tunnels))
	for _, t := range s.Tunnels {
		switch t.State {
		case TunnelRunning, TunnelStarting, TunnelFailed, TunnelUnhealthy, TunnelStopped:
		default:
			return errors.New("invalid tunnel state")
		}
		if !ValidTunnelName(t.Name) || seen[t.Name] || !printable(t.Type, 32, false) || !printable(t.Error, MaxTunnelText, true) || !printable(t.RemoteAddr, MaxTunnelText, true) {
			return errors.New("invalid tunnel")
		}
		seen[t.Name] = true
	}
	return nil
}
