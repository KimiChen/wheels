package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strconv"
	"time"

	"github.com/VictoriaMetrics/VictoriaMetrics/lib/prompb"
	"github.com/VictoriaMetrics/VictoriaMetrics/lib/storage"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// FRP trends exist at three levels: the whole frps, one frpc, and one proxy of
// that frpc. Each level stores the totals of the live registrations shown on
// the admin page, with one coverage interval per tick regardless of how many
// proxies were measured.
type frpsSample struct {
	scope                        string
	at                           int64
	seconds, rx, tx, connections float64
	partial, partialConnections  bool
}

type FRPSPoint struct {
	AtMS                      int64    `json:"at_ms"`
	Quality                   string   `json:"quality"`
	ConnectionsQuality        string   `json:"connections_quality"`
	Samples                   int      `json:"samples"`
	CoverageSeconds           float64  `json:"coverage_seconds"`
	Connections               *float64 `json:"connections"`
	RXRecordedBytes           *string  `json:"rx_recorded_bytes"`
	TXRecordedBytes           *string  `json:"tx_recorded_bytes"`
	RXEstimatedBytesPerSecond *float64 `json:"rx_estimated_bytes_per_second"`
	TXEstimatedBytesPerSecond *float64 `json:"tx_estimated_bytes_per_second"`
}

type FRPSTrend struct {
	StepSeconds int64       `json:"step_seconds"`
	Precision   string      `json:"precision"`
	Points      []FRPSPoint `json:"points"`
}

// frpsMetric is the stored name prefix of every trend series.
const frpsMetric = "frpmonitor_tunnel_"

// frpsScope names one trend. An empty key is the whole frps. The client key
// already includes server, user and the temporary-ID flag. A proxy is known by
// its name under that client, so a re-registration continues the same trend.
func frpsScope(server, key, proxy string) string {
	id := server + "\x00" + key
	if proxy != "" {
		id += "\x00" + proxy
	}
	hash := sha256.Sum256([]byte(id))
	return hex.EncodeToString(hash[:])
}

func (s *Store) AcceptFRPSTotals(server, key, proxy string, at time.Time, elapsed time.Duration, t shared.ServerTotals, previous int) bool {
	v := &frpsSample{scope: frpsScope(server, key, proxy), at: at.UnixMilli(), connections: -1, partial: t.Rated < t.Proxies || t.Rated < previous, partialConnections: t.Counted < t.Proxies}
	if t.Connections != nil {
		v.connections, _ = strconv.ParseFloat(*t.Connections, 64)
	}
	// Totals use per-instance deltas. Never difference two sums across reloads.
	if elapsed >= 250*time.Millisecond && elapsed <= 5*time.Second {
		if t.RXRate != nil && t.TXRate != nil && (t.Rated > 0 || t.Proxies == 0 && previous == 0) {
			v.seconds = elapsed.Seconds()
			v.rx, v.tx = *t.RXRate*v.seconds, *t.TXRate*v.seconds
		}
	}
	if v.seconds == 0 && v.connections < 0 {
		return true
	}
	return s.offer(event{frps: v})
}

func (s *Store) consumeFRPS(v frpsSample) {
	add := func(field string, value float64) {
		name := storage.MarshalMetricNameRaw(nil, []prompb.Label{{Name: "__name__", Value: frpsMetric + field}, {Name: "frps_scope_id", Value: v.scope}})
		s.rows = append(s.rows, storage.MetricRow{MetricNameRaw: name, Timestamp: v.at, Value: value})
	}
	if v.connections >= 0 {
		add("connections", v.connections)
		if v.partialConnections {
			add("partial_connections", 1)
		}
	}
	if v.seconds > 0 {
		add("rx", v.rx)
		add("tx", v.tx)
		add("samples", 1)
		add("coverage", v.seconds)
		if v.partial {
			add("partial", 1)
		}
	}
	if len(s.rows) >= 512 {
		_ = s.persist(false)
	}
}

// FRPSHistory reads one trend in buckets of at least a minute. A bucket without
// samples stays unknown: nothing is interpolated across it.
func (s *Store) FRPSHistory(ctx context.Context, server, key, proxy string, from, to time.Time) (FRPSTrend, error) {
	first, last, step := bucketRange(from, to, 0)
	out := FRPSTrend{StepSeconds: int64(step / time.Second), Precision: "approximate", Points: []FRPSPoint{}}
	count := int((last.Sub(first) + step - 1) / step)
	rx := make([]float64, count)
	tx := make([]float64, count)
	means := make([]Field, count)
	partial, partialConnections := make([]bool, count), make([]bool, count)
	for i := 0; i < count; i++ {
		out.Points = append(out.Points, FRPSPoint{AtMS: first.Add(time.Duration(i) * step).UnixMilli(), Quality: "unknown", ConnectionsQuality: "unknown"})
	}
	// A scope has at most the seven series written by consumeFRPS.
	err := s.scan(ctx, frpsMetric, 7, from, to, func(field string, at int64, value float64) error {
		idx := int((at - first.UnixMilli()) / step.Milliseconds())
		p := &out.Points[idx]
		switch field {
		case "rx":
			rx[idx] += value
		case "tx":
			tx[idx] += value
		case "samples":
			p.Samples++
		case "coverage":
			p.CoverageSeconds = math.Min(step.Seconds(), p.CoverageSeconds+math.Max(0, value))
		case "connections":
			means[idx].add(value)
		case "partial":
			partial[idx] = true
		case "partial_connections":
			partialConnections[idx] = true
		}
		return nil
	}, tag{name: "frps_scope_id", value: frpsScope(server, key, proxy)})
	if err != nil {
		return out, err
	}
	number := func(v float64) *string { x := strconv.FormatFloat(v, 'f', 0, 64); return &x }
	for i := range out.Points {
		p := &out.Points[i]
		if means[i].Samples > 0 {
			v := means[i].Value
			p.Connections = &v
			p.ConnectionsQuality = "ok"
			if partialConnections[i] {
				p.ConnectionsQuality = "partial"
			}
		}
		if p.Samples > 0 && p.CoverageSeconds > 0 {
			p.Quality = "partial"
			if !partial[i] && p.CoverageSeconds >= step.Seconds() {
				p.Quality = "ok"
			}
			p.RXRecordedBytes = number(rx[i])
			p.TXRecordedBytes = number(tx[i])
			r, t := rx[i]/p.CoverageSeconds, tx[i]/p.CoverageSeconds
			p.RXEstimatedBytesPerSecond = &r
			p.TXEstimatedBytesPerSecond = &t
		}
	}
	return out, nil
}
