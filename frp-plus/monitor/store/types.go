// Package store provides optional embedded VictoriaMetrics history.
// It never owns business traffic counters, connection state or online state.
package store

import (
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type Config struct {
	// Path is a dedicated private directory, not a SQLite database file.
	Path string
	// RetentionDays defaults to 7 and is bounded at 365.
	RetentionDays  int
	ReportInterval time.Duration
	// QueueCapacity defaults to 4096 and is bounded at 65536.
	QueueCapacity int
}

// Field is one metric of a bucket: the mean of its samples, nil without any.
type Field struct {
	Value   *string `json:"value"`
	Samples int     `json:"samples"`
}
type Point struct {
	At      time.Time        `json:"at"`
	Samples int              `json:"samples"`
	Fields  map[string]Field `json:"fields"`
}
type HistoryResult struct {
	StepSeconds int64   `json:"step_seconds"`
	Points      []Point `json:"points"`
}
type ProbePoint = shared.ProbePoint
type ProbeHistoryResult struct {
	StepSeconds int64        `json:"step_seconds"`
	Points      []ProbePoint `json:"points"`
	LatestAt    *time.Time   `json:"latest_at"`
	LatencyMS   *float64     `json:"latency_ms"`
	Samples     int          `json:"samples"`
	Failures    int          `json:"failures"`
}
type Status struct {
	Degraded  bool   `json:"degraded"`
	Dropped   uint64 `json:"dropped"`
	LastError string `json:"last_error,omitempty"`
}
