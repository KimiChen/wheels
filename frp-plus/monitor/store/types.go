// Package store provides optional embedded VictoriaMetrics history.
// It never owns business traffic counters, connection state or online state.
package store

import "time"

type Config struct {
	// Path is a dedicated private directory, not a SQLite database file.
	Path string
	// RetentionDays defaults to 7 and is bounded at 365.
	RetentionDays int
	// QueueCapacity defaults to 4096 and is bounded at 65536.
	QueueCapacity int
}

// Field is the mean of the valid samples of one metric and their count.
type Field struct {
	Value   float64
	Samples int
}

// Point is one bucket: the reports it saw and the metrics that had a valid
// sample in it. A metric without one has no entry.
type Point struct {
	At      time.Time
	Samples int
	Fields  map[string]*Field
}
type HistoryResult struct {
	StepSeconds int64
	Points      []Point
}
type Status struct {
	Degraded  bool   `json:"degraded"`
	Dropped   uint64 `json:"dropped"`
	LastError string `json:"last_error,omitempty"`
}
