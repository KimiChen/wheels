package store

import (
	"context"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func TestFRPSTotalsAggregateIntervalsAndKeepScopesSeparate(t *testing.T) {
	s := openTest(t)
	at := minute()
	key := shared.ClientKey("server", "u", "c", false)
	connections, rx, tx := "3", 120.0, 90.0
	totals := shared.ServerTotals{Proxies: 2, Rated: 2, Counted: 2, Connections: &connections, RXRate: &rx, TXRate: &tx}
	if !s.AcceptFRPSTotals("server", "", "", at.Add(time.Second), time.Second, totals, 2) {
		t.Fatal("frps history rejected")
	}
	totals.Proxies = 1
	totals.Rated = 1
	totals.Counted = 1
	if !s.AcceptFRPSTotals("server", key, "", at.Add(time.Second), 2*time.Second, totals, 2) {
		t.Fatal("client history rejected")
	}
	// A proxy has its own trend under its client, apart from a namesake elsewhere.
	if !s.AcceptFRPSTotals("server", key, "web", at.Add(time.Second), 3*time.Second, totals, 1) {
		t.Fatal("proxy history rejected")
	}
	rx = 100000
	flush(t, s)
	for _, tt := range []struct {
		server, key, proxy, bytes string
		coverage                  float64
	}{
		{"server", "", "", "120", 1}, {"server", key, "", "240", 2}, {"server", key, "web", "360", 3},
		{"other", key, "", "", 0}, {"other", "", "", "", 0}, {"server", key, "other", "", 0}, {"other", key, "web", "", 0},
	} {
		h, err := s.FRPSHistory(context.Background(), tt.server, tt.key, tt.proxy, at, at.Add(time.Minute))
		if err != nil || len(h.Points) != 1 {
			t.Fatal(h, err)
		}
		p := h.Points[0]
		if tt.bytes == "" {
			if p.RXRecordedBytes != nil || p.Connections != nil {
				t.Fatal("scope leaked", tt, p)
			}
		} else if p.CoverageSeconds != tt.coverage || p.RXRecordedBytes == nil || *p.RXRecordedBytes != tt.bytes || *p.RXEstimatedBytesPerSecond != 120 || p.Connections == nil || *p.Connections != 3 {
			t.Fatal("incorrect aggregate", tt, p)
		}
	}
}

func TestFRPSIdleHistoryIncludesOnlyMeasuredZeroIntervals(t *testing.T) {
	s := openTest(t)
	at := minute()
	key := shared.ClientKey("server", "u", "idle", false)
	n := "0"
	totals := shared.ServerTotals{Connections: &n}
	// A reconnect yields a valid connection count immediately, but no rate.
	if !s.AcceptFRPSTotals("server", key, "", at.Add(time.Second), time.Second, totals, 0) {
		t.Fatal("reconnect rejected")
	}
	totals.RXRate, totals.TXRate = new(float64), new(float64)
	if !s.AcceptFRPSTotals("server", key, "", at.Add(2*time.Second), time.Second, totals, 0) {
		t.Fatal("idle sample rejected")
	}
	flush(t, s)
	h, err := s.FRPSHistory(context.Background(), "server", key, "", at, at.Add(time.Minute))
	if err != nil || len(h.Points) != 1 {
		t.Fatal(err, h)
	}
	p := h.Points[0]
	if p.Samples != 1 || p.CoverageSeconds != 1 || p.RXRecordedBytes == nil || *p.RXRecordedBytes != "0" || p.TXEstimatedBytesPerSecond == nil || *p.TXEstimatedBytesPerSecond != 0 || p.Connections == nil || *p.Connections != 0 {
		t.Fatal("idle client lost zero or counted reconnect as an interval", p)
	}
}
