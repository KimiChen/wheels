package shared

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// ServerProvider is called by one monitor background sampler, never by a
// browser request. Implementations must return bounded copies without waiting
// for busy FRP locks.
type ServerProvider func() ServerSnapshot

// ServerSnapshot is private administrative data. It deliberately excludes
// native login tokens, OIDC claims, TLS settings, metadata and plugin options.
type ServerSnapshot struct {
	StartedAtMS int64          `json:"started_at_ms,omitempty"`
	BindAddr    string         `json:"bind_addr,omitempty"`
	BindPort    int            `json:"bind_port,omitempty"`
	Totals      ServerTotals   `json:"totals"`
	Events      []ClientEvent  `json:"-"`
	State       string         `json:"state"`
	GeneratedAt time.Time      `json:"generated_at"`
	ServerID    string         `json:"server_id"`
	Clients     []ServerClient `json:"clients"`
	Proxies     []ServerProxy  `json:"proxies"`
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
	ClientKey        string        `json:"client_key"`
	Temporary        bool          `json:"temporary"`
	EndpointsPartial bool          `json:"endpoints_partial,omitempty"`
	Name             string        `json:"name"`
	Type             string        `json:"type"`
	User             string        `json:"user"`
	ClientID         string        `json:"client_id"`
	InstanceID       string        `json:"instance_id,omitempty"`
	CreatedAtMS      int64         `json:"created_at_ms,omitempty"`
	Counters         ProxyCounters `json:"counters"`
	RXRate           *float64      `json:"rx_bytes_per_second"`
	TXRate           *float64      `json:"tx_bytes_per_second"`
	Endpoints        []FRPEndpoint `json:"endpoints,omitempty"`
}

// ProxyCounters are the totals of one proxy registration since it was made.
// RX is bytes recorded from the server toward frpc; TX is the reverse. Stream
// counters advance as data flows through frps. A quality is "ok", "unsupported"
// or, when the counter was busy at sampling time, "unknown". SUDP bytes are
// unsupported: matching codecs count framed streams while mixed codecs count
// decoded datagrams, and one proxy may use both at once. The epoch changes
// with every registration, so two samples are only compared within one.
type ProxyCounters struct {
	Quality            string  `json:"quality"` // Byte quality; connection quality is independent.
	ConnectionsQuality string  `json:"connections_quality"`
	Epoch              string  `json:"epoch"`
	Connections        *string `json:"connections"`
	RXBytes            *string `json:"rx_bytes"`
	TXBytes            *string `json:"tx_bytes"`
}

// MaxProxyTrends bounds the proxies whose own trend is recorded on each tick.
const MaxProxyTrends = 1024

// ValidProxyName tells whether a proxy can have its own trend. The name is
// chosen by frpc and only ever hashed into a trend ID, so only its length is
// bounded.
func ValidProxyName(name string) bool { return name != "" && len(name) <= 256 }

// NewInstanceID returns a random UUIDv4. crypto/rand never returns an error.
func NewInstanceID() string {
	var value [16]byte
	rand.Read(value[:])
	value[6], value[8] = value[6]&0x0f|0x40, value[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", value[0:4], value[4:6], value[6:8], value[8:10], value[10:16])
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
