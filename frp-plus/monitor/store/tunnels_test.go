package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestTunnelTrendsAggregateIntervalsAndKeepScopesSeparate(t *testing.T) {
	s := openTest(t)
	at := minute()
	sample := TunnelSample{At: at.Add(time.Second), Elapsed: time.Second, RX: 120, TX: 90, Connections: 3}
	accept := func(scope TunnelScope, v TunnelSample) {
		t.Helper()
		if !s.AcceptTunnels(scope, v) {
			t.Fatal("sample rejected")
		}
	}
	accept(TunnelScope{}, sample)
	sample.Elapsed, sample.RX = 2*time.Second, 240
	accept(TunnelScope{Region: "hk"}, sample)
	sample.Elapsed, sample.RX = 3*time.Second, 360
	accept(TunnelScope{Node: "1"}, sample)
	// A tunnel has its own trend under its node, apart from a namesake elsewhere.
	sample.Elapsed, sample.RX = 4*time.Second, 480
	accept(TunnelScope{Node: "1", Tunnel: "web"}, sample)
	flush(t, s)
	for _, tt := range []struct {
		scope    TunnelScope
		bytes    string
		coverage float64
	}{
		{TunnelScope{}, "120", 1}, {TunnelScope{Region: "hk"}, "240", 2}, {TunnelScope{Node: "1"}, "360", 3}, {TunnelScope{Node: "1", Tunnel: "web"}, "480", 4},
		{TunnelScope{Region: "tyo"}, "", 0}, {TunnelScope{Node: "2"}, "", 0}, {TunnelScope{Node: "2", Tunnel: "web"}, "", 0},
		{TunnelScope{Node: "1", Tunnel: "other"}, "", 0}, {TunnelScope{Region: "1"}, "", 0},
	} {
		h, err := s.TunnelHistory(context.Background(), tt.scope, at, at.Add(time.Minute))
		if err != nil || len(h.Points) != 1 {
			t.Fatal(h, err)
		}
		p := h.Points[0]
		if tt.bytes == "" {
			if p.RXBytes != nil || p.Connections != nil || p.Quality != "unknown" {
				t.Fatal("scope leaked", tt, p)
			}
		} else if p.CoverageSeconds != tt.coverage || p.RXBytes == nil || *p.RXBytes != tt.bytes || *p.RXRate != 120 || p.Connections == nil || *p.Connections != 3 || p.Quality != "partial" {
			t.Fatal("incorrect aggregate", tt, p)
		}
	}
}

func TestTunnelTrendTellsMeasuredZeroFromMissingReadings(t *testing.T) {
	s := openTest(t)
	at := minute()
	scope := TunnelScope{Node: "1"}
	// The first reading of a session has a connection count, but no interval.
	s.AcceptTunnels(scope, TunnelSample{At: at.Add(time.Second)})
	s.AcceptTunnels(scope, TunnelSample{At: at.Add(6 * time.Second), Elapsed: 5 * time.Second})
	flush(t, s)
	h, err := s.TunnelHistory(context.Background(), scope, at, at.Add(time.Minute))
	if err != nil || len(h.Points) != 1 {
		t.Fatal(err, h)
	}
	p := h.Points[0]
	if p.Samples != 1 || p.CoverageSeconds != 5 || p.RXBytes == nil || *p.RXBytes != "0" || p.TXRate == nil || *p.TXRate != 0 || p.Connections == nil || *p.Connections != 0 {
		t.Fatal("idle node lost its zero or counted the first reading as an interval", p)
	}
}

// Readings five seconds apart cover a minute only roughly. Such a bucket is
// complete; one with a gap or with a node missing from the sum is not.
func TestTunnelTrendCompleteness(t *testing.T) {
	s := openTest(t)
	at := minute()
	for node, tt := range map[string]struct {
		readings int
		partial  bool
		want     string
	}{"full": {11, false, "ok"}, "gap": {8, false, "partial"}, "missing": {12, true, "partial"}} {
		for i := range tt.readings {
			s.AcceptTunnels(TunnelScope{Node: node}, TunnelSample{At: at.Add(time.Duration(i)*5*time.Second + time.Second), Elapsed: 5 * time.Second, RX: 1, Partial: tt.partial && i == 3})
		}
		flush(t, s)
		h, err := s.TunnelHistory(context.Background(), TunnelScope{Node: node}, at, at.Add(time.Minute))
		if err != nil || h.Points[0].Quality != tt.want {
			t.Fatal(node, err, h.Points)
		}
	}
}

// The longest window must still read when every series has a sample a second.
func TestTunnelWeekOfPerSecondSamplesInEverySeries(t *testing.T) {
	s := openTest(t)
	end := minute()
	start := end.Add(-7 * 24 * time.Hour)
	for i := range 7 * 24 * 3600 {
		// Stay below the queue capacity: a refused sample would count as a failure.
		if i%1000 == 0 {
			flush(t, s)
		}
		if !s.AcceptTunnels(TunnelScope{}, TunnelSample{At: start.Add(time.Duration(i) * time.Second), Elapsed: time.Second, RX: 10, TX: 20, Connections: 3, Partial: true}) {
			t.Fatal("sample rejected")
		}
	}
	flush(t, s)
	h, err := s.TunnelHistory(context.Background(), TunnelScope{}, start, end)
	if err != nil || s.Status().Degraded {
		t.Fatal(err, s.Status())
	}
	samples := 0
	for _, p := range h.Points {
		samples += p.Samples
	}
	if samples != 7*24*3600 || h.Points[0].Quality != "partial" {
		t.Fatal(samples, h.Points[0])
	}
}

func TestOversizedQueryIsRefusedWithoutDegradingStorage(t *testing.T) {
	s := openTest(t)
	at := minute()
	for i := range 3 {
		s.AcceptTunnels(TunnelScope{}, TunnelSample{At: at.Add(time.Duration(i) * time.Second), Elapsed: time.Second, RX: 10, TX: 20})
	}
	flush(t, s)
	limit := maxScanSamples
	maxScanSamples = 4
	t.Cleanup(func() { maxScanSamples = limit })
	if _, err := s.TunnelHistory(context.Background(), TunnelScope{}, at, at.Add(time.Minute)); !errors.Is(err, errQueryTooLarge) {
		t.Fatal(err)
	}
	if s.Status().Degraded {
		t.Fatal("an oversized query was reported as a storage failure", s.Status())
	}
}

// A line has a latency while it is up. While it is down every reading names
// the outage it belongs to, so two short ones are not taken for a long one.
func TestLineTrendTellsOutagesApart(t *testing.T) {
	s := openTest(t)
	at := minute()
	line, node := TunnelScope{Node: "8", Line: "沪日"}, TunnelScope{Node: "8"}
	first, second := at.UnixMilli()+300, at.UnixMilli()+31700
	for i := range 12 {
		check := &LineCheck{LatencyMS: int64(40 + i)}
		switch i {
		case 1, 2, 3:
			check = &LineCheck{DownSinceMS: first}
		case 5, 6:
			check = &LineCheck{DownSinceMS: second}
		}
		s.AcceptTunnels(line, TunnelSample{At: at.Add(time.Duration(i) * 5 * time.Second), Elapsed: 5 * time.Second, RX: 10, Check: check})
	}
	s.AcceptTunnels(node, TunnelSample{At: at.Add(time.Second), Elapsed: time.Second})
	flush(t, s)
	h, err := s.TunnelHistory(context.Background(), line, at, at.Add(time.Minute))
	if err != nil || len(h.Points) != 1 {
		t.Fatal(err, h)
	}
	ms := func(seconds int64) int64 { return at.UnixMilli() + seconds*1000 }
	if len(h.Outages) != 2 || h.Outages[0] != (Outage{ms(5), ms(15), false}) || h.Outages[1] != (Outage{ms(25), ms(30), false}) {
		t.Fatal(h.Outages)
	}
	// Up to the last reading that failed, the outage was not over. An earlier
	// one was, also without a reading in between that found the line up.
	for seconds, want := range map[int64][]Outage{10: {{ms(5), ms(5), true}}, 20: {{ms(5), ms(15), true}}, 25: {{ms(5), ms(15), false}}, 35: {{ms(5), ms(15), false}, {ms(25), ms(30), true}}} {
		if h, err := s.TunnelHistory(context.Background(), line, at, at.Add(time.Duration(seconds)*time.Second)); err != nil || !slices.Equal(h.Outages, want) {
			t.Errorf("after %d s: %v %v", seconds, h.Outages, err)
		}
	}
	// 40, 44 and 47 to 51.
	if p := h.Points[0]; p.LatencyMS == nil || *p.LatencyMS != 47 || *p.RXBytes != "120" {
		t.Fatal(*h.Points[0].LatencyMS, h.Points[0])
	}
	if h, err = s.TunnelHistory(context.Background(), node, at, at.Add(time.Minute)); err != nil || h.Outages != nil || h.Points[0].LatencyMS != nil || *h.Points[0].RXBytes != "0" {
		t.Fatal("the line leaked into its node", err, h)
	}
}
