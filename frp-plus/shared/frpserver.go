package shared

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// ServerProvider is called by one monitor background sampler, never by a
// browser request. Implementations must return bounded copies without waiting
// for busy FRP locks.
type ServerProvider func() ServerSnapshot

// ServerSnapshot is private administrative data. It deliberately excludes
// native login tokens, OIDC claims, TLS settings, metadata and plugin options.
type ServerSnapshot struct {
	StartedAtMS  int64          `json:"started_at_ms,omitempty"`
	BindAddr     string         `json:"bind_addr,omitempty"`
	BindPort     int            `json:"bind_port,omitempty"`
	Totals       ServerTotals   `json:"totals"`
	Events       []ClientEvent  `json:"-"`
	State        string         `json:"state"`
	GeneratedAt  time.Time      `json:"generated_at"`
	ServerID     string         `json:"server_id"`
	TrafficScope string         `json:"traffic_scope"`
	Clients      []ServerClient `json:"clients"`
	Proxies      []ServerProxy  `json:"proxies"`
}

type ServerClient struct {
	Key              string       `json:"key"`
	Totals           ServerTotals `json:"totals"`
	User             string       `json:"user"`
	RawClientID      *string      `json:"raw_client_id"`
	ClientID         string       `json:"client_id"`
	Hostname         string       `json:"hostname"`
	IP               string       `json:"ip"`
	Version          string       `json:"version"`
	WireProtocol     string       `json:"wire_protocol"`
	Online           bool         `json:"online"`
	ConnectedAtMS    int64        `json:"connected_at_ms"`
	DisconnectedAtMS int64        `json:"disconnected_at_ms,omitempty"`
}

type ServerProxy struct {
	ClientKey        string         `json:"client_key"`
	Temporary        bool           `json:"temporary"`
	EndpointsPartial bool           `json:"endpoints_partial,omitempty"`
	Name             string         `json:"name"`
	Type             string         `json:"type"`
	User             string         `json:"user"`
	ClientID         string         `json:"client_id"`
	Online           bool           `json:"online"`
	InstanceID       string         `json:"instance_id,omitempty"`
	CreatedAtMS      int64          `json:"created_at_ms,omitempty"`
	Counters         TunnelCounters `json:"counters"`
	RXRate           *float64       `json:"rx_bytes_per_second"`
	TXRate           *float64       `json:"tx_bytes_per_second"`
	Endpoints        []FRPEndpoint  `json:"endpoints,omitempty"`
}

// ClientKey uses the same fields as the native registry. Explicit client IDs
// and temporary run IDs occupy separate namespaces. No node token is involved.
func ClientKey(server, user, clientID string, temporary bool) string {
	data, _ := json.Marshal([]any{server, user, clientID, temporary})
	key := sha256.Sum256(data)
	return hex.EncodeToString(key[:])
}

type ClientEvent struct {
	Sequence     uint64 `json:"-"`
	ID           string `json:"id"`
	ClientKey    string `json:"client_key"`
	User         string `json:"user"`
	ClientID     string `json:"client_id"`
	Temporary    bool   `json:"temporary"`
	Online       bool   `json:"online"`
	OccurredAtMS int64  `json:"occurred_at_ms"`
	Missing      int64  `json:"missing,omitempty"`
}

// Coverage counts make a partial sum distinct from zero traffic.
type ServerTotals struct {
	Proxies     int      `json:"proxies"`
	Connections *string  `json:"connections"`
	RXBytes     *string  `json:"rx_bytes"`
	TXBytes     *string  `json:"tx_bytes"`
	RXRate      *float64 `json:"rx_bytes_per_second"`
	TXRate      *float64 `json:"tx_bytes_per_second"`
	Metered     int      `json:"metered"`
	Counted     int      `json:"counted"`
	Rated       int      `json:"rated"`
}

func ValidClientKey(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
