package shared

import (
	"strconv"
	"time"
)

// Both the regional monitor and the read-only overview use this public schema.
// A disclosure decision is made on the monitor before serialization. Unknown
// fields, including those nested under metrics, are never re-published.
type PublicBilling struct {
	PriceMinor   *string `json:"price_minor"`
	Currency     *string `json:"currency"`
	BillingCycle *string `json:"billing_cycle"`
	ExpiresAtMS  *int64  `json:"expires_at_ms"`
	RenewalNote  string  `json:"renewal_note"`
}
type PublicToday struct {
	Day      string `json:"day"`
	Timezone string `json:"timezone"`
	RXBytes  string `json:"rx_bytes"`
	TXBytes  string `json:"tx_bytes"`
	Partial  bool   `json:"partial"`
}
type PublicPlan struct {
	QuotaBytes      *string `json:"quota_bytes"`
	Mode            string  `json:"mode"`
	ResetMode       string  `json:"reset_mode"`
	ResetDay        int     `json:"reset_day"`
	ResetTimezone   string  `json:"reset_timezone"`
	PeriodStartAtMS *int64  `json:"period_start_at_ms"`
	PeriodEndAtMS   *int64  `json:"period_end_at_ms"`
	RXBytes         string  `json:"rx_bytes"`
	TXBytes         string  `json:"tx_bytes"`
	UsedBytes       string  `json:"used_bytes"`
	Partial         bool    `json:"partial"`
}

// PublicHardware exposes only the hardware and software summary used by public
// cards and node details. Do not embed Facts: it also contains private host
// identifiers, addresses and the exact kernel version.
type PublicHardware struct {
	OS           Field[string] `json:"os"`
	Arch         Field[string] `json:"arch"`
	Virt         Field[string] `json:"virt"`
	CPUName      Field[string] `json:"cpu_name"`
	CPUCores     Field[uint32] `json:"cpu_cores"`
	AgentVersion Field[string] `json:"agent_version"`
}

// PublicMetrics deliberately omits boot ID and network interface.
type PublicMetrics struct {
	CPU        Field[float64]   `json:"cpu"`
	Load       Field[[]float64] `json:"load"`
	MemTotal   Field[string]    `json:"mem_total"`
	MemUsed    Field[string]    `json:"mem_used"`
	SwapTotal  Field[string]    `json:"swap_total"`
	SwapUsed   Field[string]    `json:"swap_used"`
	DiskTotal  Field[string]    `json:"disk_total"`
	DiskUsed   Field[string]    `json:"disk_used"`
	NetRX      Field[string]    `json:"net_rx"`
	NetTX      Field[string]    `json:"net_tx"`
	NetRXTotal Field[string]    `json:"net_rx_total"`
	NetTXTotal Field[string]    `json:"net_tx_total"`
	Uptime     Field[string]    `json:"uptime"`
	TCP        Field[string]    `json:"tcp"`
	UDP        Field[string]    `json:"udp"`
	Procs      Field[string]    `json:"procs"`
}

// Public converts every uint64 observation to decimal text, which a browser
// reads without losing precision above 2^53.
func (m Metrics) Public() PublicMetrics {
	return PublicMetrics{
		CPU: m.CPU, Load: m.Load, MemTotal: decimal(m.MemTotal), MemUsed: decimal(m.MemUsed),
		SwapTotal: decimal(m.SwapTotal), SwapUsed: decimal(m.SwapUsed), DiskTotal: decimal(m.DiskTotal), DiskUsed: decimal(m.DiskUsed),
		NetRX: decimal(m.NetRX), NetTX: decimal(m.NetTX), NetRXTotal: decimal(m.NetRXTotal), NetTXTotal: decimal(m.NetTXTotal),
		Uptime: decimal(m.Uptime), TCP: decimal(m.TCP), UDP: decimal(m.UDP), Procs: decimal(m.Procs),
	}
}

func decimal(f Field[uint64]) Field[string] {
	out := Field[string]{Quality: f.Quality}
	if f.Value != nil {
		v := strconv.FormatUint(*f.Value, 10)
		out.Value = &v
	}
	return out
}

type PublicNode struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Session         string          `json:"session"`
	Freshness       string          `json:"freshness"`
	LastSeen        *time.Time      `json:"last_seen"`
	MetricsAt       *time.Time      `json:"metrics_at"`
	IntervalSeconds int             `json:"interval_seconds"`
	FRP             FRP             `json:"frp"`
	Hardware        *PublicHardware `json:"hardware"`
	Metrics         *PublicMetrics  `json:"metrics"`
	PublicNote      string          `json:"public_note"`
	Billing         *PublicBilling  `json:"billing,omitempty"`
	TrafficToday    *PublicToday    `json:"traffic_today"`
	TrafficPlan     *PublicPlan     `json:"traffic_plan,omitempty"`
	AccountingState string          `json:"accounting_state"`
}

type HistoryField struct {
	Value           *string `json:"value"`
	Samples         int     `json:"samples"`
	CoverageSeconds float64 `json:"coverage_seconds"`
}
type ProbePoint struct {
	At        time.Time `json:"at"`
	LatencyMS *float64  `json:"latency_ms"`
	Samples   int       `json:"samples"`
	Failures  int       `json:"failures"`
}
type HistoryPoint struct {
	At              time.Time               `json:"at"`
	Samples         int                     `json:"samples"`
	CoverageSeconds float64                 `json:"coverage_seconds"`
	CPU             *float64                `json:"cpu"`
	Load            []float64               `json:"load"`
	MemUsed         *string                 `json:"mem_used"`
	MemTotal        *string                 `json:"mem_total"`
	NetRX           *string                 `json:"net_rx"`
	NetTX           *string                 `json:"net_tx"`
	Fields          map[string]HistoryField `json:"fields"`
}
type StorageState struct {
	State   string `json:"state"`
	Dropped uint64 `json:"dropped"`
}
type PublicProbe struct {
	ID              string       `json:"id"`
	Name            string       `json:"name"`
	IntervalSeconds uint32       `json:"interval_seconds"`
	LatestAt        *time.Time   `json:"latest_at"`
	LatencyMS       *float64     `json:"latency_ms"`
	Samples         int          `json:"samples"`
	Failures        int          `json:"failures"`
	FailureRate     *float64     `json:"failure_rate"`
	Points          []ProbePoint `json:"points"`
}
type PublicHistory struct {
	NodeID      string         `json:"node_id"`
	GeneratedAt time.Time      `json:"generated_at"`
	Window      string         `json:"window"`
	StepSeconds int64          `json:"step_seconds"`
	Storage     StorageState   `json:"storage"`
	ProbesState string         `json:"probes_state"`
	Points      []HistoryPoint `json:"points"`
	Probes      []PublicProbe  `json:"probes"`
}

// PublicHistoryFields is the same allowlist on both sides of a regional link.
func PublicHistoryFields(fields map[string]HistoryField) map[string]HistoryField {
	out := make(map[string]HistoryField)
	for _, key := range []string{"cpu", "load1", "load2", "load3", "mem_used", "mem_total", "swap_used", "swap_total", "disk_used", "disk_total", "net_rx", "net_tx", "uptime", "tcp", "udp", "procs"} {
		if value, ok := fields[key]; ok {
			out[key] = value
		}
	}
	return out
}
