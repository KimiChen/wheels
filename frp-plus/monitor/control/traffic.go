package control

import (
	"math/big"
	"strconv"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// sample is one buffered write: the traffic counters of a report, or an event.
type sample struct {
	counters *counterSample
	event    *eventSample
}

type counterSample struct {
	id          string
	at          int64
	boot, iface string
	rx, tx      uint64
}

func observation(id string, at time.Time, m shared.Metrics) *counterSample {
	if m.BootID.Quality != shared.QualityOK || m.BootID.Value == nil || *m.BootID.Value == "" ||
		m.Iface.Quality != shared.QualityOK || m.Iface.Value == nil ||
		m.NetRXTotal.Quality != shared.QualityOK || m.NetRXTotal.Value == nil ||
		m.NetTXTotal.Quality != shared.QualityOK || m.NetTXTotal.Value == nil {
		return nil
	}
	// An empty iface is the collector's valid automatic interface selection.
	// BootID includes the selected-interface-set hash, so topology changes still
	// invalidate the baseline without inventing a non-empty interface label.
	return &counterSample{id: id, at: at.UnixMilli(), boot: *m.BootID.Value, iface: *m.Iface.Value, rx: *m.NetRXTotal.Value, tx: *m.NetTXTotal.Value}
}

func ptr[T any](v T) *T { return &v }

// midnight uses calendar dates rather than 24-hour durations. If local midnight
// does not exist, advance to the first representable minute on that date.
func midnight(y int, m time.Month, d int, loc *time.Location) time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	wanted := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Format("2006-01-02 15:04")
	for t.In(loc).Format("2006-01-02 15:04") < wanted {
		t = t.Add(time.Minute)
	}
	return t
}

func resetInMonth(y int, m time.Month, day int, loc *time.Location) time.Time {
	last := time.Date(y, m+1, 0, 12, 0, 0, 0, time.UTC).Day()
	if day > last {
		day = last
	}
	return midnight(y, m, day, loc)
}

func periodBounds(at time.Time, day int, loc *time.Location) (time.Time, time.Time) {
	t := at.In(loc)
	start := resetInMonth(t.Year(), t.Month(), day, loc)
	if at.Before(start) {
		prev := time.Date(t.Year(), t.Month()-1, 1, 12, 0, 0, 0, time.UTC)
		start = resetInMonth(prev.Year(), prev.Month(), day, loc)
	}
	next := time.Date(start.Year(), start.Month()+1, 1, 12, 0, 0, 0, time.UTC)
	return start, resetInMonth(next.Year(), next.Month(), day, loc)
}

// refresh starts a new day or a new plan period once the old one has ended and
// reports whether it changed the node. Both follow the store's calendar.
func (s *Store) refresh(n *Node, at time.Time) bool {
	changed := false
	if day := at.In(s.cfg.Location).Format("2006-01-02"); n.TrafficDay == nil || *n.TrafficDay != day {
		n.TrafficDay = ptr(day)
		n.TrafficTodayRXBytes, n.TrafficTodayTXBytes = "0", "0"
		changed = true
	}
	if n.TrafficPeriodStartAtMS == nil || n.TrafficPeriodEndAtMS == nil || at.UnixMilli() >= *n.TrafficPeriodEndAtMS {
		start, end := periodBounds(at, n.TrafficResetDay, s.cfg.Location)
		n.TrafficPeriodStartAtMS, n.TrafficPeriodEndAtMS = ptr(start.UnixMilli()), ptr(end.UnixMilli())
		n.TrafficPeriodRXBytes, n.TrafficPeriodTXBytes, n.TrafficAdjustmentBytes = "0", "0", "0"
		changed = true
	}
	return changed
}

// addFraction adds the part of a delta spanning from..to that falls after
// boundary, in proportion to time.
func addFraction(current string, delta uint64, from, to, boundary int64) string {
	if boundary >= to {
		return current
	}
	n := new(big.Int).SetUint64(delta)
	if boundary > from {
		n.Mul(n, big.NewInt(to-boundary))
		n.Quo(n, big.NewInt(to-from))
	}
	return n.Add(n, number(current)).String()
}

func (s *Store) observe(n *Node, next counterSample) bool {
	// Duplicate/reordered reports cannot move the durable baseline backwards.
	if n.CounterReceivedAtMS != nil && next.at <= *n.CounterReceivedAtMS {
		return false
	}
	at := time.UnixMilli(next.at)
	// A queued report from before midnight must not restore yesterday after a
	// current snapshot has already advanced the row to today's date.
	refreshAt := at
	if now := s.cfg.Now(); now.After(refreshAt) {
		refreshAt = now
	}
	s.refresh(n, refreshAt)
	dayStart, _ := time.Parse("2006-01-02", *n.TrafficDay)
	dayBoundary := midnight(dayStart.Year(), dayStart.Month(), dayStart.Day(), s.cfg.Location).UnixMilli()
	periodBoundary := *n.TrafficPeriodStartAtMS
	valid := n.CounterReceivedAtMS != nil && n.CounterBootID != nil && n.CounterInterface != nil && n.CounterRXBytes != nil && n.CounterTXBytes != nil
	var oldRX, oldTX uint64
	if valid {
		var e1, e2 error
		oldRX, e1 = strconv.ParseUint(*n.CounterRXBytes, 10, 64)
		oldTX, e2 = strconv.ParseUint(*n.CounterTXBytes, 10, 64)
		valid = e1 == nil && e2 == nil && *n.CounterBootID == next.boot && *n.CounterInterface == next.iface && oldRX <= next.rx && oldTX <= next.tx
	}
	// Without a matching earlier baseline (first report, another boot or
	// interface set, a counter that went backwards) this sample only becomes
	// the new baseline.
	if valid {
		from := *n.CounterReceivedAtMS
		rx, tx := next.rx-oldRX, next.tx-oldTX
		n.TrafficTodayRXBytes = addFraction(n.TrafficTodayRXBytes, rx, from, next.at, dayBoundary)
		n.TrafficTodayTXBytes = addFraction(n.TrafficTodayTXBytes, tx, from, next.at, dayBoundary)
		n.TrafficPeriodRXBytes = addFraction(n.TrafficPeriodRXBytes, rx, from, next.at, periodBoundary)
		n.TrafficPeriodTXBytes = addFraction(n.TrafficPeriodTXBytes, tx, from, next.at, periodBoundary)
	}
	n.CounterBootID, n.CounterInterface = ptr(next.boot), ptr(next.iface)
	n.CounterRXBytes, n.CounterTXBytes = ptr(strconv.FormatUint(next.rx, 10)), ptr(strconv.FormatUint(next.tx, 10))
	n.CounterReceivedAtMS = ptr(next.at)
	return true
}
