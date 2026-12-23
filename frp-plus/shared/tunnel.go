package shared

import (
	"errors"
	"fmt"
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
	// MaxForwards bounds the ports one machine forwards, for all its lines
	// together.
	MaxForwards = 128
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
	// Forwards are the ports this machine passes on as a hop of a line. They
	// are no tunnels: what they carry is counted again where it arrives.
	Forwards []Forward `json:"forwards,omitempty"`
	// Checks holds one result for every next hop that is watched.
	Checks []LineCheck `json:"checks,omitempty"`
}

// LineCheck tells whether the frps at the end of a line answers this machine
// through its next hop.
type LineCheck struct {
	Target string `json:"target"`
	// Port is the control port of that frps, on every hop.
	Port int `json:"port"`
	// SinceMS is when the line came up or went down, 0 before the first result.
	SinceMS int64 `json:"since_ms"`
	// LatencyMS is how long the frps took to answer. It means nothing while
	// Error says why it did not.
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// Forward is one port, for TCP and UDP together.
type Forward struct {
	Port int `json:"port"`
	// Target is the next hop as the list names it.
	Target string `json:"target"`
	// Error is why the port cannot be opened, for either protocol.
	Error string `json:"error,omitempty"`
	// Connections counts TCP only.
	Connections uint64 `json:"connections"`
	// RXBytes arrived from the side of the visitor, TXBytes went back there.
	RXBytes uint64 `json:"rx_bytes"`
	TXBytes uint64 `json:"tx_bytes"`
}

// ForwardList is everything one machine passes on for its lines. A new list
// replaces the one before as a whole.
type ForwardList []ForwardConfig

// ForwardConfig passes ports of a machine on to the next hop of a line. The
// port number stays the same on every hop.
type ForwardConfig struct {
	Target string `json:"target"`
	// Ports is empty while a line has nothing to carry and is only watched.
	Ports []int `json:"ports"`
	// Check is the control port of the frps at the end of the line, which is
	// watched from here. The hops that follow have to forward it.
	Check int `json:"check"`
}

// Validate is the limit of what a monitor can make of a machine. Only ports of
// the scheme pass, and as the number stays the same on the way, a list can
// neither open nor reach the usual ports of other services.
func (l ForwardList) Validate() error {
	seen := map[int]bool{}
	for _, f := range l {
		if !ValidHost(f.Target) {
			return errors.New("the target of a forward must be a host name or an IP address without a port")
		}
		if PortRegion(f.Check) == 0 {
			return fmt.Errorf("the control port %d belongs to no region", f.Check)
		}
		for _, port := range f.Ports {
			if PortRegion(port) == 0 || seen[port] {
				return fmt.Errorf("forwarded port %d is repeated or belongs to no region", port)
			}
			seen[port] = true
		}
	}
	if len(seen) > MaxForwards || len(l) > MaxForwards {
		return fmt.Errorf("at most %d ports can be forwarded", MaxForwards)
	}
	return nil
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

// PortRegion is the number of the region a public port belongs to, 0 for a port
// outside of the scheme.
func PortRegion(port int) int {
	if number := port/1000 - 20; number >= 1 && number <= 9 {
		return number
	}
	return 0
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
	if len(s.Forwards) > MaxForwards {
		return errors.New("too many forwards")
	}
	last := 0
	for _, f := range s.Forwards {
		// In ascending order, so no port appears twice.
		if f.Port <= last || f.Port > 65535 || !ValidHost(f.Target) || !printable(f.Error, MaxTunnelText, true) {
			return errors.New("invalid forward")
		}
		last = f.Port
	}
	if len(s.Checks) > MaxForwards {
		return errors.New("too many line checks")
	}
	for _, c := range s.Checks {
		if !ValidHost(c.Target) || c.Port < 1 || c.Port > 65535 || c.SinceMS < 0 || c.LatencyMS < 0 || !printable(c.Error, MaxTunnelText, true) {
			return errors.New("invalid line check")
		}
	}
	return nil
}
