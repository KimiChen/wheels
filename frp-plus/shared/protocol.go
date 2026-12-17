// Package shared defines version 1 of the independent FRP Plus protocol.
// It has no dependency on FRP's client/server packages or transport implementation.
package shared

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	SchemaVersion  = 1
	MaxFrameBytes  = 256 * 1024
	MaxStringBytes = 1024
	MaxProbeTasks  = 64
)

// Quality distinguishes a genuine zero from the absence of a usable sample.
type Quality string

const (
	QualityOK          Quality = "ok"
	QualityWarmingUp   Quality = "warming_up"
	QualityUnavailable Quality = "unavailable"
	QualityUnsupported Quality = "unsupported"
)

// Field always carries both value and quality. A non-ok value must be null.
type Field[T any] struct {
	Value   *T      `json:"value"`
	Quality Quality `json:"quality"`
}

type Facts struct {
	Hostname     Field[string] `json:"hostname"`
	OS           Field[string] `json:"os"`
	Kernel       Field[string] `json:"kernel"`
	Arch         Field[string] `json:"arch"`
	Virt         Field[string] `json:"virt"`
	CPUName      Field[string] `json:"cpu_name"`
	CPUCores     Field[uint32] `json:"cpu_cores"`
	AgentVersion Field[string] `json:"agent_version"`
	IPv4         Field[string] `json:"ipv4"`
	IPv6         Field[string] `json:"ipv6"`
}

type Metrics struct {
	CPU        Field[float64]   `json:"cpu"`
	Load       Field[[]float64] `json:"load"`
	MemTotal   Field[uint64]    `json:"mem_total"`
	MemUsed    Field[uint64]    `json:"mem_used"`
	SwapTotal  Field[uint64]    `json:"swap_total"`
	SwapUsed   Field[uint64]    `json:"swap_used"`
	DiskTotal  Field[uint64]    `json:"disk_total"`
	DiskUsed   Field[uint64]    `json:"disk_used"`
	NetRX      Field[uint64]    `json:"net_rx"`
	NetTX      Field[uint64]    `json:"net_tx"`
	NetRXTotal Field[uint64]    `json:"net_rx_total"`
	NetTXTotal Field[uint64]    `json:"net_tx_total"`
	BootID     Field[string]    `json:"boot_id"`
	Iface      Field[string]    `json:"iface"`
	Uptime     Field[uint64]    `json:"uptime"`
	TCP        Field[uint64]    `json:"tcp"`
	UDP        Field[uint64]    `json:"udp"`
	Procs      Field[uint64]    `json:"procs"`
}

// FRP summarizes the agent's own frpc. Proxy names, types and local targets
// stay on the agent: these three values are all the monitor shows. It says
// nothing about which frps client the host is; the monitor reads that from its
// own frps.
type FRP struct {
	ControlState string `json:"control_state"`
	ProxyTotal   uint32 `json:"proxy_total"`
	ProxyRunning uint32 `json:"proxy_running"`
}

// Hello opens a session. One connection is one session, and the node it
// belongs to comes from the token, so no frame carries an identity. Probe
// states whether this agent runs probe tasks.
type Hello struct {
	Schema int   `json:"schema"`
	Probe  bool  `json:"probe"`
	Facts  Facts `json:"facts"`
	FRP    *FRP  `json:"frp,omitempty"`
}

// HelloResult answers hello with the sampling interval the monitor expects.
type HelloResult struct {
	ReportInterval uint32 `json:"report_interval"`
}

type Report struct {
	Facts   *Facts   `json:"facts,omitempty"`
	Metrics *Metrics `json:"metrics,omitempty"`
	FRP     *FRP     `json:"frp,omitempty"`
}

type PingTask struct {
	ID       string `json:"id"`
	Target   string `json:"target"`
	Interval uint32 `json:"interval"`
}

type PingTasks struct {
	Version uint64     `json:"version"`
	Tasks   []PingTask `json:"tasks"`
}

type PingResult struct {
	TaskVersion uint64  `json:"task_version"`
	TaskID      string  `json:"task_id"`
	LatencyMS   float64 `json:"latency_ms"`
}

// Frame contains exactly one message body. ID is the JSON-RPC request id that
// the answer to hello echoes.
type Frame struct {
	ID         string
	Hello      *Hello
	Report     *Report
	Network    *NetworkSnapshot
	PingTasks  *PingTasks
	PingResult *PingResult
}

// StrictJSON decodes exactly one JSON value into target. Unknown fields,
// trailing data and invalid UTF-8 are rejected, so a peer speaking another
// revision fails on its first message instead of being half understood.
// Everything else follows encoding/json: an omitted field keeps its zero value,
// and the caller's validation decides whether that value is acceptable.
func StrictJSON(data []byte, target any) error {
	if !utf8.Valid(data) {
		return errors.New("invalid JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}

// DecodeFrame parses and validates one JSON-RPC 2.0 method frame. The byte
// limit is enforced by the connection's read limit. It does not authenticate
// or rate-limit.
func DecodeFrame(data []byte) (*Frame, error) {
	var wire struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      string          `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := StrictJSON(data, &wire); err != nil {
		return nil, err
	}
	if wire.JSONRPC != "2.0" || len(wire.ID) > 64 {
		return nil, errors.New("invalid JSON-RPC envelope")
	}
	f := &Frame{ID: wire.ID}
	var body interface{ Validate() error }
	switch wire.Method {
	case "hello":
		f.Hello = new(Hello)
		body = f.Hello
	case "report":
		f.Report = new(Report)
		body = f.Report
	case "network.addresses":
		f.Network = new(NetworkSnapshot)
		body = f.Network
	case "ping.tasks":
		f.PingTasks = new(PingTasks)
		body = f.PingTasks
	case "ping.result":
		f.PingResult = new(PingResult)
		body = f.PingResult
	default:
		return nil, errors.New("unsupported method")
	}
	if err := StrictJSON(wire.Params, body); err != nil {
		return nil, err
	}
	if err := body.Validate(); err != nil {
		return nil, err
	}
	return f, nil
}

func bounded(s string, max int, empty bool) bool {
	return (empty || strings.TrimSpace(s) != "") && len(s) <= max && utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\r\n")
}
func validateField[T any](name string, f Field[T], check func(T) bool) error {
	switch f.Quality {
	case QualityOK:
		if f.Value == nil || (check != nil && !check(*f.Value)) {
			return fmt.Errorf("%s: invalid ok value", name)
		}
	case QualityWarmingUp, QualityUnavailable, QualityUnsupported:
		if f.Value != nil {
			return fmt.Errorf("%s: non-ok value must be null", name)
		}
	default:
		return fmt.Errorf("%s: invalid or missing quality", name)
	}
	return nil
}
func validText(s string) bool    { return bounded(s, MaxStringBytes, false) }
func nonnegative(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 }
func (f Facts) Validate() error {
	for _, item := range []struct {
		name  string
		value Field[string]
	}{
		{"hostname", f.Hostname}, {"os", f.OS}, {"kernel", f.Kernel}, {"arch", f.Arch}, {"virt", f.Virt}, {"cpu_name", f.CPUName}, {"agent_version", f.AgentVersion},
	} {
		if err := validateField(item.name, item.value, validText); err != nil {
			return err
		}
	}
	if err := validateField("cpu_cores", f.CPUCores, func(n uint32) bool { return n > 0 }); err != nil {
		return err
	}
	if err := validateField("ipv4", f.IPv4, func(s string) bool { return net.ParseIP(s) != nil && net.ParseIP(s).To4() != nil }); err != nil {
		return err
	}
	return validateField("ipv6", f.IPv6, func(s string) bool { return net.ParseIP(s) != nil && net.ParseIP(s).To4() == nil })
}
func (m Metrics) Validate() error {
	if err := validateField("cpu", m.CPU, func(n float64) bool { return nonnegative(n) && n <= 100 }); err != nil {
		return err
	}
	if err := validateField("load", m.Load, func(v []float64) bool {
		return len(v) == 3 && nonnegative(v[0]) && nonnegative(v[1]) && nonnegative(v[2])
	}); err != nil {
		return err
	}
	for _, item := range []struct {
		name  string
		value Field[uint64]
	}{
		{"mem_total", m.MemTotal}, {"mem_used", m.MemUsed}, {"swap_total", m.SwapTotal}, {"swap_used", m.SwapUsed}, {"disk_total", m.DiskTotal}, {"disk_used", m.DiskUsed},
		{"net_rx", m.NetRX}, {"net_tx", m.NetTX}, {"net_rx_total", m.NetRXTotal}, {"net_tx_total", m.NetTXTotal}, {"uptime", m.Uptime}, {"tcp", m.TCP}, {"udp", m.UDP}, {"procs", m.Procs},
	} {
		if err := validateField(item.name, item.value, nil); err != nil {
			return err
		}
	}
	if err := validateField("boot_id", m.BootID, validText); err != nil {
		return err
	}
	if err := validateField("iface", m.Iface, func(s string) bool { return bounded(s, MaxStringBytes, true) }); err != nil {
		return err
	}
	for _, pair := range [][2]Field[uint64]{{m.MemUsed, m.MemTotal}, {m.SwapUsed, m.SwapTotal}, {m.DiskUsed, m.DiskTotal}} {
		if pair[0].Value != nil && pair[1].Value != nil && *pair[0].Value > *pair[1].Value {
			return errors.New("used capacity exceeds total")
		}
	}
	if (m.NetRXTotal.Quality == QualityOK || m.NetTXTotal.Quality == QualityOK) && (m.BootID.Quality != QualityOK || m.Iface.Quality != QualityOK) {
		return errors.New("valid network counters require boot_id and iface")
	}
	return nil
}
func (f *FRP) Validate() error {
	if f == nil {
		return nil
	}
	switch f.ControlState {
	case "unknown", "connecting", "connected", "disconnected", "error":
	default:
		return errors.New("invalid FRP control state")
	}
	if f.ProxyRunning > f.ProxyTotal {
		return errors.New("running proxies exceed the total")
	}
	return nil
}
func (h Hello) Validate() error {
	if h.Schema != SchemaVersion {
		return errors.New("unsupported schema")
	}
	if err := h.Facts.Validate(); err != nil {
		return err
	}
	return h.FRP.Validate()
}
func (r Report) Validate() error {
	if r.Facts != nil {
		if err := r.Facts.Validate(); err != nil {
			return err
		}
	}
	if r.Metrics != nil {
		if err := r.Metrics.Validate(); err != nil {
			return err
		}
	}
	return r.FRP.Validate()
}
func (p PingTasks) Validate() error {
	if p.Version == 0 || len(p.Tasks) > MaxProbeTasks {
		return errors.New("tasks require a positive version and at most 64 items")
	}
	seen := map[string]bool{}
	for _, t := range p.Tasks {
		if !bounded(t.ID, 128, false) || seen[t.ID] || !bounded(t.Target, 256, false) || t.Interval < 5 || t.Interval > 3600 {
			return errors.New("invalid or duplicate probe task")
		}
		seen[t.ID] = true
		host, port, err := net.SplitHostPort(t.Target)
		if err != nil || strings.TrimSpace(host) == "" || strings.ContainsAny(host, " \t\r\n/@\\") {
			return errors.New("probe target must be host:port")
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return errors.New("probe target requires port 1..65535")
		}
	}
	return nil
}
func (p PingResult) Validate() error {
	if p.TaskVersion == 0 || !bounded(p.TaskID, 128, false) || (!nonnegative(p.LatencyMS) && p.LatencyMS != -1) || p.LatencyMS > 900 {
		return errors.New("invalid ping result")
	}
	return nil
}
