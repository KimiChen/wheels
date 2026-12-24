package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/VictoriaMetrics/VictoriaMetrics/lib/prompb"
	"github.com/VictoriaMetrics/VictoriaMetrics/lib/storage"
)

// TunnelScope names one trend: all tunnels, those of one region, those of one
// node, or a single tunnel of a node. A tunnel is known by its name under its
// node, so taking it down and up again continues the same trend. With Line it
// is what a node passes on for that line, and how it sees the line's end.
type TunnelScope struct{ Region, Node, Tunnel, Line string }

// id turns the scope into a label of fixed length: tunnel names are free text.
func (v TunnelScope) id() string {
	text := v.Region + "\x00" + v.Node + "\x00" + v.Tunnel
	if v.Line != "" {
		text += "\x00" + v.Line
	}
	hash := sha256.Sum256([]byte(text))
	return hex.EncodeToString(hash[:])
}

// TunnelSample is one reading of a scope.
type TunnelSample struct {
	At time.Time
	// Elapsed is the time RX and TX were recorded in. It is 0 when there was no
	// earlier reading to compare with; the sample then has connections only.
	Elapsed     time.Duration
	RX, TX      float64
	Connections float64
	// Partial marks a sum that a node of the scope is missing from, because
	// that node has just connected.
	Partial bool
	// Check is the last look at the end of a line, nil where nobody looks.
	Check *LineCheck
}

// LineCheck is either a latency or, while the line is down, since when.
type LineCheck struct{ LatencyMS, DownSinceMS int64 }

// Outage is a time in which the end of a line did not answer. It ends with the
// last reading that said so.
type Outage struct {
	FromMS int64 `json:"from_ms"`
	ToMS   int64 `json:"to_ms"`
	// Ongoing says that no reading found the line up again. Whether it still
	// is down depends on how old the last one is: the machine may be away.
	Ongoing bool `json:"ongoing"`
}

type TunnelPoint struct {
	AtMS int64 `json:"at_ms"`
	// Quality is ok, partial or unknown and speaks of the bytes. Connections
	// has a value of its own, or none.
	Quality         string   `json:"quality"`
	Samples         int      `json:"samples"`
	CoverageSeconds float64  `json:"coverage_seconds"`
	Connections     *float64 `json:"connections"`
	RXBytes         *string  `json:"rx_bytes"`
	TXBytes         *string  `json:"tx_bytes"`
	RXRate          *float64 `json:"rx_bytes_per_second"`
	TXRate          *float64 `json:"tx_bytes_per_second"`
	LatencyMS       *float64 `json:"latency_ms,omitempty"`
}

type TunnelTrend struct {
	StepSeconds int64         `json:"step_seconds"`
	Points      []TunnelPoint `json:"points"`
	// Outages are in order of time, and only a line has them.
	Outages []Outage `json:"outages,omitempty"`
}

// tunnelMetric is the stored name prefix of every trend series.
const tunnelMetric = "frpmonitor_tunnel_"

// tunnelSeries is the number of series consumeTunnels writes per scope.
const tunnelSeries = 8

// fullCoverage is the part of a bucket that counts as all of it. Readings are
// seconds apart and rarely fall on the edge of a bucket, so the time they
// cover inside it is a little more or less than its length.
const fullCoverage = 0.9

type tunnelReading struct {
	scope string
	TunnelSample
}

// AcceptTunnels never blocks: it queues the sample or drops it.
func (s *Store) AcceptTunnels(scope TunnelScope, v TunnelSample) bool {
	return s.offer(event{tunnels: &tunnelReading{scope.id(), v}})
}

func (s *Store) consumeTunnels(v tunnelReading) {
	add := func(field string, value float64) {
		name := storage.MarshalMetricNameRaw(nil, []prompb.Label{{Name: "__name__", Value: tunnelMetric + field}, {Name: "tunnel_scope", Value: v.scope}})
		s.rows = append(s.rows, storage.MetricRow{MetricNameRaw: name, Timestamp: v.At.UnixMilli(), Value: value})
	}
	add("connections", v.Connections)
	if v.Elapsed > 0 {
		add("rx", v.RX)
		add("tx", v.TX)
		add("samples", 1)
		add("coverage", v.Elapsed.Seconds())
		if v.Partial {
			add("partial", 1)
		}
	}
	if c := v.Check; c != nil && c.DownSinceMS != 0 {
		// The value names the outage, so readings that belong together are found
		// again. Whole seconds, because the storage keeps about 15 digits.
		add("down", float64(c.DownSinceMS/1000))
	} else if c != nil {
		add("latency", float64(c.LatencyMS))
	}
	if len(s.rows) >= 512 {
		_ = s.persist(false)
	}
}

// TunnelHistory reads one trend in buckets of at least a minute. A bucket
// without samples stays unknown: nothing is interpolated across it.
func (s *Store) TunnelHistory(ctx context.Context, scope TunnelScope, from, to time.Time) (TunnelTrend, error) {
	first, last, step := bucketRange(from, to, 0)
	out := TunnelTrend{StepSeconds: int64(step / time.Second), Points: []TunnelPoint{}}
	count := int((last.Sub(first) + step - 1) / step)
	rx, tx := make([]float64, count), make([]float64, count)
	means, partial := make([]Field, count), make([]bool, count)
	latencies, outages := make([]Field, count), map[float64]*Outage{}
	var answered int64
	for i := range count {
		out.Points = append(out.Points, TunnelPoint{AtMS: first.Add(time.Duration(i) * step).UnixMilli(), Quality: "unknown"})
	}
	err := s.scan(ctx, tunnelMetric, tunnelSeries, from, to, func(field string, at int64, value float64) error {
		i := int((at - first.UnixMilli()) / step.Milliseconds())
		p := &out.Points[i]
		switch field {
		case "rx":
			rx[i] += value
		case "tx":
			tx[i] += value
		case "samples":
			p.Samples++
		case "coverage":
			p.CoverageSeconds = math.Min(step.Seconds(), p.CoverageSeconds+value)
		case "connections":
			means[i].add(value)
		case "partial":
			partial[i] = true
		case "latency":
			latencies[i].add(value)
			answered = max(answered, at)
		case "down":
			if o := outages[value]; o == nil {
				outages[value] = &Outage{FromMS: at, ToMS: at}
			} else {
				o.FromMS, o.ToMS = min(o.FromMS, at), max(o.ToMS, at)
			}
		}
		return nil
	}, tag{name: "tunnel_scope", value: scope.id()})
	if err != nil {
		return out, err
	}
	number := func(v float64) *string { x := strconv.FormatFloat(v, 'f', 0, 64); return &x }
	for _, o := range outages {
		out.Outages = append(out.Outages, *o)
	}
	slices.SortFunc(out.Outages, func(a, b Outage) int { return int(a.FromMS - b.FromMS) })
	if last := len(out.Outages) - 1; last >= 0 {
		out.Outages[last].Ongoing = out.Outages[last].ToMS > answered
	}
	for i := range out.Points {
		p := &out.Points[i]
		if means[i].Samples > 0 {
			p.Connections = &means[i].Value
		}
		if latencies[i].Samples > 0 {
			p.LatencyMS = &latencies[i].Value
		}
		if p.Samples == 0 || p.CoverageSeconds <= 0 {
			continue
		}
		p.Quality = "partial"
		if !partial[i] && p.CoverageSeconds >= fullCoverage*step.Seconds() {
			p.Quality = "ok"
		}
		p.RXBytes, p.TXBytes = number(rx[i]), number(tx[i])
		r, t := rx[i]/p.CoverageSeconds, tx[i]/p.CoverageSeconds
		p.RXRate, p.TXRate = &r, &t
	}
	return out, nil
}
