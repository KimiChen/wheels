package shared

import (
	"net/url"
	"strconv"
	"time"
)

// The types below are what visitors see of a node. A value that is not named
// here never reaches them.
type PublicBilling struct {
	Price       string `json:"price"`
	ExpiresAtMS *int64 `json:"expires_at_ms"`
	RenewalNote string `json:"renewal_note"`
}
type PublicToday struct {
	Day      string `json:"day"`
	Timezone string `json:"timezone"`
	RXBytes  string `json:"rx_bytes"`
	TXBytes  string `json:"tx_bytes"`
}
type PublicPlan struct {
	QuotaBytes      *string `json:"quota_bytes"`
	Mode            string  `json:"mode"`
	ResetDay        int     `json:"reset_day"`
	PeriodStartAtMS *int64  `json:"period_start_at_ms"`
	PeriodEndAtMS   *int64  `json:"period_end_at_ms"`
	RXBytes         string  `json:"rx_bytes"`
	TXBytes         string  `json:"tx_bytes"`
	UsedBytes       string  `json:"used_bytes"`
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
		DiskTotal: decimal(m.DiskTotal), DiskUsed: decimal(m.DiskUsed),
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

// Region names the region of a node. The ID stands in for the name when the
// region is no longer configured.
type Region struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type PublicNode struct {
	ID              string          `json:"id"`
	Region          Region          `json:"region"`
	Name            string          `json:"name"`
	Session         string          `json:"session"`
	Freshness       string          `json:"freshness"`
	LastSeen        *time.Time      `json:"last_seen"`
	MetricsAt       *time.Time      `json:"metrics_at"`
	IntervalSeconds int             `json:"interval_seconds"`
	Hardware        *PublicHardware `json:"hardware"`
	Metrics         *PublicMetrics  `json:"metrics"`
	PublicNote      string          `json:"public_note"`
	Billing         *PublicBilling  `json:"billing,omitempty"`
	TrafficToday    *PublicToday    `json:"traffic_today"`
	TrafficPlan     *PublicPlan     `json:"traffic_plan,omitempty"`
	AccountingState string          `json:"accounting_state"`
}

// HistoryWindow is one of the windows a history query may ask for.
type HistoryWindow struct {
	Span time.Duration
	// Step is the bucket width of a node's history in this window. A tunnel
	// trend takes the narrowest step that keeps the window within 500 buckets.
	Step time.Duration
}

// HistoryWindows are the windows every history endpoint accepts.
var HistoryWindows = map[string]HistoryWindow{
	"1h":  {time.Hour, time.Minute},
	"6h":  {6 * time.Hour, time.Minute},
	"24h": {24 * time.Hour, 5 * time.Minute},
	"7d":  {7 * 24 * time.Hour, 30 * time.Minute},
}

type HistoryPoint struct {
	At        time.Time `json:"at"`
	Samples   int       `json:"samples"`
	CPU       *float64  `json:"cpu"`
	Load      []float64 `json:"load"`
	MemUsed   *string   `json:"mem_used"`
	MemTotal  *string   `json:"mem_total"`
	DiskUsed  *string   `json:"disk_used"`
	DiskTotal *string   `json:"disk_total"`
	NetRX     *string   `json:"net_rx"`
	NetTX     *string   `json:"net_tx"`
}
type StorageState struct {
	State   string `json:"state"`
	Dropped uint64 `json:"dropped"`
}
type PublicHistory struct {
	NodeID      string         `json:"node_id"`
	GeneratedAt time.Time      `json:"generated_at"`
	Window      string         `json:"window"`
	StepSeconds int64          `json:"step_seconds"`
	Storage     StorageState   `json:"storage"`
	Points      []HistoryPoint `json:"points"`
}

// ParseHistoryWindow reads the query of a public history request. window is
// the only parameter and an absent one means one hour. Anything else is refused
// instead of being silently ignored, so a mistyped name cannot pass for the
// default window.
func ParseHistoryWindow(query url.Values) (string, HistoryWindow, bool) {
	name := query.Get("window")
	if name == "" {
		name = "1h"
	}
	given := query["window"]
	window, valid := HistoryWindows[name]
	return name, window, valid && len(given) <= 1 && len(query) == len(given)
}
