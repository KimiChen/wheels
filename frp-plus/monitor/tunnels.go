package monitor

import (
	"context"
	"errors"
	"math/bits"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/store"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// minTunnelInterval keeps two reports that arrive together after a stall from
// being compared: the later one waits for the next and covers the whole time.
const minTunnelInterval = 250 * time.Millisecond

type tunnelBytes struct{ rx, tx uint64 }
type tunnelRate struct{ rx, tx float64 }

// tunnelState is what the monitor keeps of one node's tunnels. The node sends
// its status only when it changed, ahead of the report it belongs to, so the
// status held here is the current one whenever a report arrives.
type tunnelState struct {
	status *shared.FRPStatus
	// base holds the counters at the report of baseAt. Both start over with
	// every session: the agent may have restarted in between. Forwards are in
	// it as well, under forwardKey.
	base   map[string]tunnelBytes
	baseAt time.Time
	// rates covers the time between the last two compared reports, nil before
	// the second one of a session.
	rates map[string]tunnelRate
}

// forwardKey names a forwarded port beside the tunnels. No tunnel has such a
// name: the protocol refuses control characters.
func forwardKey(port int) string { return "\x00" + strconv.Itoa(port) }

// sample compares the tunnels with the previous report. elapsed is the time the
// new rates cover, 0 for the first report of a session; ok is false when this
// report is not to be recorded. A tunnel that was not there before, or whose
// counters went back, has counted from zero since.
func (t *tunnelState) sample(now time.Time) (elapsed time.Duration, ok bool) {
	if t.status == nil {
		return 0, false
	}
	elapsed = now.Sub(t.baseAt)
	if t.base != nil && elapsed < minTunnelInterval {
		return 0, false
	}
	next := make(map[string]tunnelBytes, len(t.status.Tunnels))
	rates := make(map[string]tunnelRate, len(t.status.Tunnels))
	compare := func(name string, rx, tx uint64) {
		old := t.base[name]
		if rx < old.rx || tx < old.tx {
			old = tunnelBytes{}
		}
		next[name] = tunnelBytes{rx, tx}
		rates[name] = tunnelRate{float64(rx-old.rx) / elapsed.Seconds(), float64(tx-old.tx) / elapsed.Seconds()}
	}
	for _, v := range t.status.Tunnels {
		compare(v.Name, v.RXBytes, v.TXBytes)
	}
	for _, v := range t.status.Forwards {
		compare(forwardKey(v.Port), v.RXBytes, v.TXBytes)
	}
	first := t.base == nil
	t.base, t.baseAt = next, now
	if first {
		return 0, true
	}
	t.rates = rates
	return elapsed, true
}

// tunnelSum adds up tunnels. Connections and rates only include nodes that
// report right now, bytes include the last known counters of the others.
type tunnelSum struct {
	tunnels, running   int
	connections        uint64
	rx, tx             uint64
	rate               tunnelRate
	live, rated        int
	nodes, unconnected int
}

func add(a, b uint64) uint64 {
	if sum, carry := bits.Add64(a, b, 0); carry == 0 {
		return sum
	}
	return 1<<64 - 1
}

func (a *tunnelSum) add(t *tunnelState, live bool) {
	a.nodes++
	if t.status == nil {
		return
	}
	for _, v := range t.status.Tunnels {
		a.tunnels++
		a.rx, a.tx = add(a.rx, v.RXBytes), add(a.tx, v.TXBytes)
		if !live {
			continue
		}
		if v.State == shared.TunnelRunning {
			a.running++
		}
		if v.Connections != nil {
			a.connections = add(a.connections, *v.Connections)
		}
		r := t.rates[v.Name]
		a.rate.rx, a.rate.tx = a.rate.rx+r.rx, a.rate.tx+r.tx
	}
	if !live {
		return
	}
	a.live++
	if t.rates != nil {
		a.rated++
	}
	if t.status.ConnectedAtMS == 0 {
		a.unconnected++
	}
}

func (a *tunnelSum) merge(b tunnelSum) {
	a.tunnels, a.running = a.tunnels+b.tunnels, a.running+b.running
	a.connections, a.rx, a.tx = add(a.connections, b.connections), add(a.rx, b.rx), add(a.tx, b.tx)
	a.rate.rx, a.rate.tx = a.rate.rx+b.rate.rx, a.rate.tx+b.rate.tx
	a.live, a.rated = a.live+b.live, a.rated+b.rated
	a.nodes, a.unconnected = a.nodes+b.nodes, a.unconnected+b.unconnected
}

// tunnelTotals is a sum as the admin page receives it.
type tunnelTotals struct {
	Nodes int `json:"nodes"`
	// Connected counts the nodes whose frpc is signed in to its frps.
	Connected int `json:"connected"`
	Tunnels   int `json:"tunnels"`
	Running   int `json:"running"`
	// Connections and the rates are null while no node of the scope reports.
	Connections *string  `json:"connections"`
	RXBytes     string   `json:"rx_bytes"`
	TXBytes     string   `json:"tx_bytes"`
	RXRate      *float64 `json:"rx_bytes_per_second"`
	TXRate      *float64 `json:"tx_bytes_per_second"`
}

func (a *tunnelSum) totals() tunnelTotals {
	out := tunnelTotals{Nodes: a.nodes, Connected: a.live - a.unconnected, Tunnels: a.tunnels, Running: a.running,
		RXBytes: strconv.FormatUint(a.rx, 10), TXBytes: strconv.FormatUint(a.tx, 10)}
	if a.live > 0 {
		connections := strconv.FormatUint(a.connections, 10)
		out.Connections = &connections
	}
	if a.rated > 0 {
		rate := a.rate
		out.RXRate, out.TXRate = &rate.rx, &rate.tx
	}
	return out
}

type adminTunnel struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	State       string   `json:"state"`
	Error       string   `json:"error"`
	RemoteAddr  string   `json:"remote_addr"`
	Connections *string  `json:"connections"`
	RXBytes     string   `json:"rx_bytes"`
	TXBytes     string   `json:"tx_bytes"`
	RXRate      *float64 `json:"rx_bytes_per_second"`
	TXRate      *float64 `json:"tx_bytes_per_second"`
}

// adminForward is a port the node passes on. It is in no total: a tunnel at the
// end of the line counts the same bytes.
type adminForward struct {
	Port        int      `json:"port"`
	Target      string   `json:"target"`
	Error       string   `json:"error"`
	Connections *string  `json:"connections"`
	RXBytes     string   `json:"rx_bytes"`
	TXBytes     string   `json:"tx_bytes"`
	RXRate      *float64 `json:"rx_bytes_per_second"`
	TXRate      *float64 `json:"tx_bytes_per_second"`
}

// adminCheck is the view of a node down one line. The latency is null while the
// line is down.
type adminCheck struct {
	Target    string `json:"target"`
	Port      int    `json:"port"`
	SinceMS   int64  `json:"since_ms"`
	LatencyMS *int64 `json:"latency_ms"`
	Error     string `json:"error"`
}

// adminTunnels is null in the node's row until the node has told about its
// frpc. While the node does not report, everything in it is the last known.
type adminTunnels struct {
	Live          bool           `json:"live"`
	ConnectedAtMS int64          `json:"connected_at_ms"`
	Omitted       int            `json:"omitted"`
	Totals        tunnelTotals   `json:"totals"`
	Tunnels       []adminTunnel  `json:"tunnels"`
	Forwards      []adminForward `json:"forwards"`
	Checks        []adminCheck   `json:"checks"`
}

func (t *tunnelState) admin(live bool) *adminTunnels {
	if t.status == nil {
		return nil
	}
	var sum tunnelSum
	sum.add(t, live)
	out := &adminTunnels{Live: live, ConnectedAtMS: t.status.ConnectedAtMS, Omitted: t.status.Omitted, Totals: sum.totals(), Tunnels: make([]adminTunnel, 0, len(t.status.Tunnels)), Forwards: make([]adminForward, 0, len(t.status.Forwards)), Checks: make([]adminCheck, 0, len(t.status.Checks))}
	for _, v := range t.status.Tunnels {
		row := adminTunnel{Name: v.Name, Type: v.Type, State: v.State, Error: v.Error, RemoteAddr: v.RemoteAddr,
			RXBytes: strconv.FormatUint(v.RXBytes, 10), TXBytes: strconv.FormatUint(v.TXBytes, 10)}
		if live && v.Connections != nil {
			n := strconv.FormatUint(*v.Connections, 10)
			row.Connections = &n
		}
		if live && t.rates != nil {
			r := t.rates[v.Name]
			row.RXRate, row.TXRate = &r.rx, &r.tx
		}
		out.Tunnels = append(out.Tunnels, row)
	}
	for _, v := range t.status.Forwards {
		row := adminForward{Port: v.Port, Target: v.Target, Error: v.Error, RXBytes: strconv.FormatUint(v.RXBytes, 10), TXBytes: strconv.FormatUint(v.TXBytes, 10)}
		if live {
			n := strconv.FormatUint(v.Connections, 10)
			row.Connections = &n
		}
		if live && t.rates != nil {
			r := t.rates[forwardKey(v.Port)]
			row.RXRate, row.TXRate = &r.rx, &r.tx
		}
		out.Forwards = append(out.Forwards, row)
	}
	for _, v := range t.status.Checks {
		row := adminCheck{Target: v.Target, Port: v.Port, SinceMS: v.SinceMS, Error: v.Error}
		if v.SinceMS != 0 && v.Error == "" {
			row.LatencyMS = &v.LatencyMS
		}
		out.Checks = append(out.Checks, row)
	}
	return out
}

// reporting tells whether what a node last said still holds: it is connected
// and its reports keep coming. Caller holds mu.
func (s *Service) reporting(n *node, now time.Time) bool {
	return n.conn != nil && !n.metricsAt.IsZero() && now.Sub(n.metricsAt) <= s.staleAfter()
}

// recordTunnels stores the trends of one node and its tunnels. Like the calls
// around it in accept, it only queues. Caller holds mu.
func (s *Service) recordTunnels(n *node, now time.Time, elapsed time.Duration) {
	var sum tunnelSum
	sum.add(&n.tunnels, true)
	id := n.config.ID
	s.store.AcceptTunnels(store.TunnelScope{Node: id}, tunnelSample(now, elapsed, &sum))
	for _, v := range n.tunnels.status.Tunnels {
		r := n.tunnels.rates[v.Name]
		sample := store.TunnelSample{At: now, Elapsed: elapsed, RX: r.rx * elapsed.Seconds(), TX: r.tx * elapsed.Seconds()}
		if v.Connections != nil {
			sample.Connections = float64(*v.Connections)
		}
		s.store.AcceptTunnels(store.TunnelScope{Node: id, Tunnel: v.Name}, sample)
	}
	for _, l := range s.cfg.Lines {
		for i, h := range l.Hops {
			if strconv.FormatInt(h.Node, 10) == id {
				s.recordLine(n, now, elapsed, l, i)
			}
		}
	}
}

// recordLine stores what one hop passes on for a line, and how it sees the end
// of it. Ports of other lines through the same machine lead elsewhere or have
// the number of another region.
func (s *Service) recordLine(n *node, now time.Time, elapsed time.Duration, l shared.LineConfig, hop int) {
	region, _ := s.regionConfig(l.Region)
	next := l.Addr
	if next == "" {
		next = region.ServerAddr
	}
	if hop+1 < len(l.Hops) {
		next = l.Hops[hop+1].Addr
	}
	sample, found := store.TunnelSample{At: now, Elapsed: elapsed}, false
	for _, f := range n.tunnels.status.Forwards {
		if number := shared.PortRegion(f.Port); f.Target != next || f.Port == region.ServerPort || number != 0 && number != region.Number {
			continue
		}
		found = true
		r := n.tunnels.rates[forwardKey(f.Port)]
		sample.RX, sample.TX = sample.RX+r.rx*elapsed.Seconds(), sample.TX+r.tx*elapsed.Seconds()
		sample.Connections += float64(f.Connections)
	}
	for _, c := range n.tunnels.status.Checks {
		if c.Target != next || c.Port != region.ServerPort || c.SinceMS == 0 {
			continue
		}
		found = true
		sample.Check = &store.LineCheck{LatencyMS: c.LatencyMS}
		if c.Error != "" {
			sample.Check = &store.LineCheck{DownSinceMS: c.SinceMS}
		}
	}
	if found {
		s.store.AcceptTunnels(store.TunnelScope{Node: n.config.ID, Line: l.Name}, sample)
	}
}

func tunnelSample(now time.Time, elapsed time.Duration, sum *tunnelSum) store.TunnelSample {
	return store.TunnelSample{At: now, Elapsed: elapsed, RX: sum.rate.rx * elapsed.Seconds(), TX: sum.rate.tx * elapsed.Seconds(),
		Connections: float64(sum.connections), Partial: sum.rated < sum.live}
}

// regionSums adds up the current state by region, without the relays: they have
// no tunnels. Caller holds mu.
func (s *Service) regionSums(now time.Time) (map[string]*tunnelSum, tunnelSum) {
	regions, all := map[string]*tunnelSum{}, tunnelSum{}
	for _, n := range s.nodes {
		if n.config.Region == shared.RelayRegion {
			continue
		}
		var one tunnelSum
		one.add(&n.tunnels, s.reporting(n, now))
		if regions[n.config.Region] == nil {
			regions[n.config.Region] = &tunnelSum{}
		}
		regions[n.config.Region].merge(one)
		all.merge(one)
	}
	return regions, all
}

// tunnelLoop records the trends of the regions and of all nodes together. The
// nodes report at different moments, so these sums are read off at a pace of
// their own.
func (s *Service) tunnelLoop() {
	defer s.wg.Done()
	if s.store == nil {
		return
	}
	interval := time.Duration(s.cfg.ReportIntervalSeconds) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	last := time.Now()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-ticker.C:
			// A suspended machine skips ticks; the rates say nothing about them.
			elapsed := min(now.Sub(last), 2*interval)
			last = now
			s.recordRegions(now, elapsed)
		}
	}
}

func (s *Service) recordRegions(now time.Time, elapsed time.Duration) {
	s.mu.Lock()
	regions, all := s.regionSums(now)
	s.mu.Unlock()
	record := func(scope store.TunnelScope, sum *tunnelSum) {
		// Without a reporting node nothing is known, which is not zero traffic.
		if sum.rated > 0 {
			s.store.AcceptTunnels(scope, tunnelSample(now, elapsed, sum))
		}
	}
	for id, sum := range regions {
		record(store.TunnelScope{Region: id}, sum)
	}
	record(store.TunnelScope{}, &all)
}

type storageInfo struct {
	State         string `json:"state"`
	RetentionDays int    `json:"retention_days"`
}

type tunnelParams struct {
	region, node, tunnel, line, cursor, window string
	limit                                      int
}

var errQuery = errors.New("invalid query")

// tunnelQuery reads the query of one admin endpoint. Each endpoint names the
// keys it accepts, and every value is checked here, so the stores are handed
// clean input.
func (s *Service) tunnelQuery(r *http.Request, allowed ...string) (tunnelParams, error) {
	p := tunnelParams{window: "1h", limit: 50}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return p, errQuery
	}
	for name, entries := range q {
		if len(entries) != 1 || !slices.Contains(allowed, name) {
			return p, errQuery
		}
		v, ok := entries[0], true
		switch name {
		case "region":
			p.region, ok = v, shared.ValidRegionID(v)
		case "node_id":
			p.node, ok = v, validNodeID(v)
		case "tunnel":
			p.tunnel, ok = v, shared.ValidTunnelName(v)
		case "line":
			p.line, ok = v, shared.ValidTunnelName(v)
		case "cursor":
			p.cursor, ok = v, validNodeID(v)
		case "window":
			_, ok = shared.HistoryWindows[v]
			p.window = v
		case "limit":
			p.limit, err = strconv.Atoi(v)
			ok = err == nil && p.limit >= 1 && p.limit <= 200
		}
		if !ok {
			return p, errQuery
		}
	}
	// Tunnels and lines are only known under a node, and a node has one region.
	if (p.tunnel != "" || p.line != "") && p.node == "" || p.tunnel != "" && p.line != "" || p.node != "" && p.region != "" {
		return p, errQuery
	}
	return p, nil
}

// handleTunnelAdmin serves the stored side of the tunnel page: the trend of a
// scope, and when its nodes went up and down.
func (s *Service) handleTunnelAdmin(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != "tunnels/history" && path != "events" {
		return false
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return true
	}
	select {
	case s.queries <- struct{}{}:
		defer func() { <-s.queries }()
	default:
		http.Error(w, "try later", http.StatusServiceUnavailable)
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	now := time.Now()
	if path == "events" {
		q, err := s.tunnelQuery(r, "region", "node_id", "limit", "cursor")
		if err != nil {
			http.Error(w, "invalid query", http.StatusBadRequest)
			return true
		}
		page, err := s.control.Events(ctx, q.region, q.node, q.cursor, q.limit)
		if err != nil {
			controlError(w, r, err)
			return true
		}
		adminJSON(w, 200, page)
		return true
	}
	q, err := s.tunnelQuery(r, "region", "node_id", "tunnel", "line", "window")
	if err != nil {
		http.Error(w, "invalid query", http.StatusBadRequest)
		return true
	}
	trend := store.TunnelTrend{StepSeconds: 60, Points: []store.TunnelPoint{}}
	if s.store != nil {
		trend, err = s.store.TunnelHistory(ctx, store.TunnelScope{Region: q.region, Node: q.node, Tunnel: q.tunnel, Line: q.line}, now.Add(-shared.HistoryWindows[q.window].Span), now)
		if err != nil {
			http.Error(w, "history unavailable", http.StatusServiceUnavailable)
			return true
		}
	}
	adminJSON(w, 200, struct {
		GeneratedAtMS int64       `json:"generated_at_ms"`
		Storage       storageInfo `json:"storage"`
		store.TunnelTrend
	}{now.UnixMilli(), storageInfo{s.storageStatus().State, s.cfg.RetentionDays}, trend})
	return true
}
