package shared

import (
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

const (
	// Local frps snapshots are bounded by count and validated field lengths.
	// There is no Agent frame to encode. Align with the live series budget.
	MaxTunnelObjects = 1024
	MaxTunnelEvents  = 128
)

// TunnelProvider supplies private observations, never configuration or secrets.
// It runs in the same process and returns detached, bounded snapshots without
// waiting for a busy native lock. Callers must not infer removals from an
// incomplete inventory.
type TunnelProvider func() TunnelSnapshot

// Sequence bounds describe the included replay window, not an acknowledgement.
// A receiver detects missing events using its last committed source sequence.
// Epochs identify process instances; they never authenticate a client or node.
type TunnelSnapshot struct {
	State         string         `json:"state"`
	Source        string         `json:"source"`
	ProcessEpoch  string         `json:"process_epoch"`
	CollectedAtMS int64          `json:"collected_at_ms"`
	FirstSequence string         `json:"first_sequence"`
	LastSequence  string         `json:"last_sequence"`
	DroppedEvents string         `json:"dropped_events"`
	Objects       []TunnelObject `json:"objects"`
	Events        []TunnelEvent  `json:"events"`
}

type TunnelIdentity struct {
	Temporary   bool    `json:"temporary,omitempty"`
	ServerID    string  `json:"server_id"`
	User        string  `json:"user"`
	RawClientID *string `json:"raw_client_id"`
	RawName     string  `json:"raw_name"`
	Kind        string  `json:"kind"`
	Protocol    string  `json:"protocol"`
	Quality     string  `json:"quality"`
}

type TunnelState struct {
	Status        string `json:"status"`
	LocalState    string `json:"local_state"`
	RemoteState   string `json:"remote_state"`
	P2PState      string `json:"p2p_state"`
	FallbackState string `json:"fallback_state"`
	ErrorCode     string `json:"error_code"`
}

// RX is bytes recorded from the server toward frpc; TX is the reverse.
// Stream counters advance as data flows through frps. SUDP
// bytes are unsupported: matching codecs count framed streams while mixed
// codecs count decoded datagrams, and one proxy may use both simultaneously.
type TunnelCounters struct {
	Quality            string  `json:"quality"` // Byte quality; connection quality is independent.
	ConnectionsQuality string  `json:"connections_quality"`
	Epoch              string  `json:"epoch"`
	Accounting         string  `json:"accounting"`
	ByteScope          string  `json:"byte_scope"`
	Connections        *string `json:"connections"`
	RXBytes            *string `json:"rx_bytes"`
	TXBytes            *string `json:"tx_bytes"`
}

type TunnelObject struct {
	InstanceID  string         `json:"instance_id"`
	Identity    TunnelIdentity `json:"identity"`
	State       TunnelState    `json:"state"`
	Counters    TunnelCounters `json:"counters"`
	CreatedAtMS int64          `json:"created_at_ms"`
	ClosedAtMS  *int64         `json:"closed_at_ms"`
}

type TunnelEvent struct {
	Sequence     string       `json:"sequence"`
	OccurredAtMS int64        `json:"occurred_at_ms"`
	Code         string       `json:"code"`
	Object       TunnelObject `json:"object"`
}

func EmptyTunnelSnapshot(source, state string) TunnelSnapshot {
	return TunnelSnapshot{Source: source, State: state, FirstSequence: "0", LastSequence: "0", DroppedEvents: "0", Objects: []TunnelObject{}, Events: []TunnelEvent{}}
}

func tunnelUint(value string) (uint64, bool) {
	v, err := strconv.ParseUint(value, 10, 64)
	return v, err == nil && strconv.FormatUint(v, 10) == value
}

func tunnelTime(value int64) bool { return value >= 946684800000 && value <= 9214646400000 }

// Clone detaches the pointers of an object before it is handed to another goroutine.
func (o TunnelObject) Clone() TunnelObject {
	clone := func(p *string) *string {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	o.Identity.RawClientID = clone(o.Identity.RawClientID)
	o.Counters.RXBytes = clone(o.Counters.RXBytes)
	o.Counters.TXBytes = clone(o.Counters.TXBytes)
	o.Counters.Connections = clone(o.Counters.Connections)
	if o.ClosedAtMS != nil {
		v := *o.ClosedAtMS
		o.ClosedAtMS = &v
	}
	return o
}

// SameTunnelOrigin compares immutable native instance metadata. The control
// store uses it to refuse a stored instance whose identity would change.
func SameTunnelOrigin(a, b TunnelObject) bool {
	x, y := a.Identity, b.Identity
	clientEqual := x.RawClientID == nil && y.RawClientID == nil || x.RawClientID != nil && y.RawClientID != nil && *x.RawClientID == *y.RawClientID
	return a.InstanceID == b.InstanceID && x.ServerID == y.ServerID && x.User == y.User && x.Temporary == y.Temporary && clientEqual && x.RawName == y.RawName && x.Kind == y.Kind && x.Protocol == y.Protocol && x.Quality == y.Quality && a.CreatedAtMS == b.CreatedAtMS && a.Counters.Epoch == b.Counters.Epoch && a.Counters.Accounting == b.Counters.Accounting && a.Counters.ByteScope == b.Counters.ByteScope
}

func (o TunnelObject) Validate(source string) error {
	i, s, c := o.Identity, o.State, o.Counters
	if !ValidInstanceID(o.InstanceID) || !detailText(i.ServerID, 128, false) || !detailText(i.User, 128, true) || !detailText(i.RawName, 256, false) || i.Kind != "proxy" || !detailEnum(i.Protocol, "tcp", "udp", "http", "https", "tcpmux", "stcp", "sudp", "xtcp") || !detailEnum(i.Quality, "stable", "instance_only") || !tunnelTime(o.CreatedAtMS) || (o.ClosedAtMS != nil && !tunnelTime(*o.ClosedAtMS)) {
		return errors.New("invalid tunnel identity")
	}
	if i.RawClientID != nil && !detailText(*i.RawClientID, 128, false) || i.Quality == "stable" && (i.RawClientID == nil || i.Temporary) {
		return errors.New("invalid stable tunnel identity")
	}
	if !detailEnum(s.Status, "starting", "registered", "running", "error", "closed", "unknown") || !detailEnum(s.LocalState, "unknown", "configured", "starting", "listening", "error", "closed") || !detailEnum(s.RemoteState, "unknown", "connecting", "connected", "error", "closed") || !detailEnum(s.P2PState, "unknown", "connecting", "connected", "failed") || !detailEnum(s.FallbackState, "unknown", "active", "failed") || !detailEnum(s.ErrorCode, "", "start_failed", "listen_failed", "plugin_failed", "remote_failed", "p2p_failed", "fallback_failed", "connection_failed", "health_check_failed", "counter_invalid") {
		return errors.New("invalid tunnel state")
	}
	if source == "server" && (i.Kind != "proxy" || s.LocalState != "unknown" || s.RemoteState != "unknown" || s.P2PState != "unknown" || s.FallbackState != "unknown") {
		return errors.New("invalid server tunnel state")
	}
	if !detailEnum(c.Quality, "ok", "unknown", "unsupported") || !detailEnum(c.ConnectionsQuality, "ok", "unknown", "unsupported") || !detailEnum(c.Accounting, "stream_io", "connection_close", "datagram", "not_observed") || !detailEnum(c.ByteScope, "forwarded_stream", "datagram_payload", "not_observed") {
		return errors.New("invalid tunnel counter scope")
	}
	validateValue := func(quality string, value *string) bool {
		if quality == "ok" {
			if value == nil {
				return false
			}
			_, ok := tunnelUint(*value)
			return ok
		}
		return value == nil
	}
	if !validateValue(c.Quality, c.RXBytes) || !validateValue(c.Quality, c.TXBytes) || !validateValue(c.ConnectionsQuality, c.Connections) {
		return errors.New("invalid tunnel counter value or quality")
	}
	if c.Quality == "unsupported" && c.ConnectionsQuality == "unsupported" {
		if c.Epoch != "" {
			return errors.New("unsupported counters cannot have an epoch")
		}
	} else if !ValidInstanceID(c.Epoch) {
		return errors.New("observed counters require an epoch")
	}
	if c.ConnectionsQuality != "unsupported" && (source != "server" || i.Protocol == "udp" || i.Protocol == "xtcp") {
		return errors.New("connection count is not observed")
	}
	if c.Quality == "unsupported" {
		if c.Accounting != "not_observed" || c.ByteScope != "not_observed" {
			return errors.New("unsupported bytes require unknown accounting")
		}
	} else {
		if source != "server" || i.Protocol == "xtcp" || i.Protocol == "sudp" {
			return errors.New("byte counters are not observed uniformly")
		}
		if i.Protocol == "udp" {
			if c.Accounting != "datagram" || c.ByteScope != "datagram_payload" {
				return errors.New("invalid datagram accounting")
			}
		} else if (c.Accounting != "connection_close" && c.Accounting != "stream_io") || c.ByteScope != "forwarded_stream" {
			return errors.New("invalid stream accounting")
		}
	}
	return nil
}

var nativeInstanceID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// NewInstanceID returns a random UUIDv4. crypto/rand never returns an error.
func NewInstanceID() string {
	var value [16]byte
	rand.Read(value[:])
	value[6], value[8] = value[6]&0x0f|0x40, value[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", value[0:4], value[4:6], value[6:8], value[8:10], value[10:16])
}

func ValidInstanceID(id string) bool { return nativeInstanceID.MatchString(id) }
