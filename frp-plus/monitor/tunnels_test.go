package monitor

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/monitor/store"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

func tunnel(name string, connections, rx, tx uint64) shared.Tunnel {
	return shared.Tunnel{Name: name, Type: "tcp", State: shared.TunnelRunning, RemoteAddr: ":6000", Connections: &connections, RXBytes: rx, TXBytes: tx}
}

func TestTunnelRatesCompareReportsOfOneSession(t *testing.T) {
	at := time.Now()
	state := tunnelState{status: &shared.FRPStatus{ConnectedAtMS: 1, Tunnels: []shared.Tunnel{tunnel("web", 1, 1000, 100)}}}
	if elapsed, ok := state.sample(at); !ok || elapsed != 0 || state.rates != nil {
		t.Fatal("one report establishes no rate")
	}
	// Two reports that arrive together are not compared; the next one covers
	// the whole time since the last comparison.
	state.status = &shared.FRPStatus{ConnectedAtMS: 1, Tunnels: []shared.Tunnel{tunnel("web", 1, 1500, 100)}}
	if _, ok := state.sample(at.Add(time.Millisecond)); ok {
		t.Fatal("compared reports of the same moment")
	}
	state.status = &shared.FRPStatus{ConnectedAtMS: 1, Tunnels: []shared.Tunnel{tunnel("new", 0, 50, 0), tunnel("web", 1, 2000, 300)}}
	if elapsed, ok := state.sample(at.Add(5 * time.Second)); !ok || elapsed != 5*time.Second || state.rates["web"] != (tunnelRate{200, 40}) || state.rates["new"] != (tunnelRate{10, 0}) {
		t.Fatal(elapsed, state.rates)
	}
	// Nothing was sent because nothing changed: that is a measured zero.
	if _, ok := state.sample(at.Add(10 * time.Second)); !ok || state.rates["web"] != (tunnelRate{}) {
		t.Fatal(state.rates)
	}
	// Counters that went back were started over.
	state.status = &shared.FRPStatus{ConnectedAtMS: 1, Tunnels: []shared.Tunnel{tunnel("web", 0, 500, 5)}}
	if _, ok := state.sample(at.Add(15 * time.Second)); !ok || state.rates["web"] != (tunnelRate{100, 1}) {
		t.Fatal(state.rates)
	}
}

func TestTunnelSumsOnlyCountRatesOfReportingNodes(t *testing.T) {
	var sum tunnelSum
	live := tunnelState{status: &shared.FRPStatus{ConnectedAtMS: 1, Tunnels: []shared.Tunnel{tunnel("a", 2, 10, 20), {Name: "b", Type: "udp", State: shared.TunnelFailed, RXBytes: 1<<64 - 1}}}, rates: map[string]tunnelRate{"a": {3, 4}}}
	gone := tunnelState{status: &shared.FRPStatus{ConnectedAtMS: 1, Tunnels: []shared.Tunnel{tunnel("c", 9, 0, 5)}}, rates: map[string]tunnelRate{"c": {100, 100}}}
	unknown, signedOut := tunnelState{}, tunnelState{status: &shared.FRPStatus{}}
	if v := (&tunnelSum{}).totals(); v.Connections != nil || v.RXRate != nil || v.RXBytes != "0" {
		t.Fatal("an empty scope claims measurements", v)
	}
	sum.add(&gone, false)
	if v := sum.totals(); v.Connections != nil || v.RXRate != nil || v.TXBytes != "5" || v.Tunnels != 1 || v.Running != 0 || v.Connected != 0 {
		t.Fatal("a node that is gone still has connections", v)
	}
	sum.add(&live, true)
	sum.add(&unknown, true)
	sum.add(&signedOut, true)
	v := sum.totals()
	if v.Nodes != 4 || v.Connected != 1 || v.Tunnels != 3 || v.Running != 1 || *v.Connections != "2" || v.RXBytes != "18446744073709551615" || v.TXBytes != "25" || *v.RXRate != 3 || *v.TXRate != 4 {
		t.Fatalf("%+v", v)
	}
}

// report sends a status and the report it belongs to and waits for the monitor
// to have taken over both.
func report(t *testing.T, s *Service, c *websocket.Conn, status *shared.FRPStatus) {
	t.Helper()
	if status != nil {
		send(t, c, "frp.status", "", status)
	}
	deliver(t, s, c, "report", fixture(t, "report-first").Report)
}

func TestTunnelsReachAdministratorsAloneAndBecomeTrends(t *testing.T) {
	cfg, token := p2Config(t)
	cfg.GitHubClientID, cfg.GitHubClientSecret, cfg.GitHubAdminIDs = "synthetic-client", "synthetic-oauth-secret", []int64{42}
	cfg.GitHubCallbackURL = "http://127.0.0.1:1/api/admin/v1/auth/github/callback"
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.cfg.GitHubCallbackURL = "http://" + s.Address() + "/api/admin/v1/auth/github/callback"
	s.admin.github.callback, s.admin.github.client = s.cfg.GitHubCallbackURL, githubFixtureClient("operator")
	cookie, _ := login(t, s, "github-test")
	from := time.Now()
	c := dial(t, s, token)
	if s.adminSnapshot().Nodes[0].FRP != nil {
		t.Fatal("tunnels before the node told of any")
	}
	failed := shared.Tunnel{Name: "secret-failed", Type: "udp", State: shared.TunnelFailed, Error: "port already used"}
	report(t, s, c, &shared.FRPStatus{ConnectedAtMS: 5, Omitted: 1, Tunnels: []shared.Tunnel{failed, tunnel("secret-web", 1, 1000, 100)}})
	time.Sleep(minTunnelInterval)
	report(t, s, c, &shared.FRPStatus{ConnectedAtMS: 5, Omitted: 1, Tunnels: []shared.Tunnel{failed, tunnel("secret-web", 3, 5000, 300)}})

	view := s.adminSnapshot()
	frp := view.Nodes[0].FRP
	if view.Nodes[0].Region != (shared.Region{ID: "hk", Name: "香港"}) || frp == nil || !frp.Live || frp.ConnectedAtMS != 5 || frp.Omitted != 1 || len(frp.Tunnels) != 2 {
		t.Fatalf("%+v", frp)
	}
	if v := frp.Tunnels[0]; v.Error != "port already used" || v.State != "failed" || v.Connections != nil || *v.RXRate != 0 {
		t.Fatalf("%+v", v)
	}
	if v := frp.Tunnels[1]; *v.Connections != "3" || v.RXBytes != "5000" || *v.RXRate <= 0 || *v.RXRate > 4000/minTunnelInterval.Seconds() || v.RemoteAddr != ":6000" {
		t.Fatalf("%+v", v)
	}
	if len(view.Regions) != 2 || view.Regions[0].Totals.Nodes != 1 || view.Regions[0].Totals.Connected != 1 || view.Regions[1].Totals.Nodes != 0 || *view.Totals.Connections != "3" {
		t.Fatalf("%+v %+v", view.Regions, view.Totals)
	}
	data, _ := json.Marshal(s.snapshot(time.Now()))
	private, _ := json.Marshal(view)
	for _, name := range []string{"secret-web", "port already used", ":6000", "connected_at_ms", "server_addr", "hk.example.invalid"} {
		if strings.Contains(string(data), name) {
			t.Fatalf("visitors can see %q", name)
		}
	}
	for _, token := range []string{"frp secret", "another-token"} {
		if strings.Contains(string(private), token) {
			t.Fatal("the admin page received an FRP token")
		}
	}

	// All four levels have a trend.
	s.recordRegions(time.Now(), time.Second)
	flushStore(t, s)
	for query, bytes := range map[string]bool{"": true, "&region=hk": true, "&node_id=1": true, "&node_id=1&tunnel=secret-web": true,
		"&region=tyo": false, "&node_id=2": false, "&node_id=1&tunnel=other": false} {
		r := adminRequest(t, s, "GET", "/api/admin/v1/tunnels/history?window=1h"+query, "", cookie, "", nil)
		expectStatus(t, r, 200)
		var out struct {
			Storage storageInfo `json:"storage"`
			Points  []struct {
				RX          *string  `json:"rx_bytes"`
				Connections *float64 `json:"connections"`
			} `json:"points"`
		}
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil || out.Storage.State != "ready" {
			t.Fatal(query, err, out)
		}
		found := false
		for _, p := range out.Points {
			found = found || p.RX != nil && *p.RX != "0" && p.Connections != nil
		}
		if found != bytes {
			t.Fatalf("trend of %q: %+v", query, out.Points[len(out.Points)-1])
		}
	}

	// The node is gone: what it said last stays, without claims about now.
	c.Close()
	eventually(t, func() bool { return !s.adminSnapshot().Nodes[0].FRP.Live })
	view = s.adminSnapshot()
	if v := view.Nodes[0].FRP; v.Totals.Connections != nil || v.Tunnels[1].RXRate != nil || v.Tunnels[1].RXBytes != "5000" || view.Totals.Connections != nil {
		t.Fatalf("%+v", v)
	}
	// Both sessions left a record, and only the changes.
	if err := s.control.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	page, err := s.control.Events(context.Background(), "", "1", "", 10)
	if err != nil || len(page.Items) != 3 || page.Items[0].Kind != control.EventNode || page.Items[0].Online || page.Items[1].Kind != control.EventFRP || !page.Items[1].Online || page.Items[2].OccurredAtMS < from.UnixMilli() {
		t.Fatal(page, err)
	}
}

// frpc can lose its frps and sign in again between two reports. The status then
// names a later sign-in, and the interruption is recorded.
func TestShortFRPInterruptionIsRecorded(t *testing.T) {
	s, token := testMonitor(t)
	c := dial(t, s, token)
	for _, since := range []int64{1000, 1000, 2000, 0, 3000} {
		report(t, s, c, &shared.FRPStatus{ConnectedAtMS: since, Tunnels: []shared.Tunnel{}})
	}
	if err := s.control.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	page, err := s.control.Events(context.Background(), "", "1", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	var frp []bool
	for _, v := range slices.Backward(page.Items) {
		if v.Kind == control.EventFRP {
			frp = append(frp, v.Online)
		}
	}
	if !slices.Equal(frp, []bool{true, false, true, false, true}) {
		t.Fatal(frp)
	}
}

// Rotating a token ends the session, so the node was away until it is back.
// Stopping this program is no event of any node.
func TestNodeEventsFollowTheSession(t *testing.T) {
	s, token := testMonitor(t)
	dial(t, s, token)
	next := randomToken()
	if err := s.control.RotateToken(context.Background(), "1", tokenHash(next)); err != nil {
		t.Fatal(err)
	}
	s.refreshConfiguration()
	dial(t, s, next)
	eventually(t, func() bool {
		if s.control.Flush(context.Background()) != nil {
			return false
		}
		page, err := s.control.Events(context.Background(), "", "1", "", 20)
		return err == nil && len(page.Items) == 3 && page.Items[0].Online && !page.Items[1].Online && page.Items[2].Online
	})
	path := s.cfg.DatabaseFile
	s.Close()
	db, err := control.Open(control.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if page, err := db.Events(context.Background(), "", "1", "", 20); err != nil || len(page.Items) != 3 {
		t.Fatal(page, err)
	}
}

func TestInvalidTunnelStatusEndsTheSession(t *testing.T) {
	s, token := testMonitor(t)
	for name, status := range map[string]any{
		"unknown state": shared.FRPStatus{Tunnels: []shared.Tunnel{{Name: "a", Type: "tcp", State: "odd"}}},
		"same name":     shared.FRPStatus{Tunnels: []shared.Tunnel{tunnel("a", 0, 0, 0), tunnel("a", 0, 0, 0)}},
		"line break":    shared.FRPStatus{Tunnels: []shared.Tunnel{tunnel("a\nb", 0, 0, 0)}},
		"unknown field": map[string]any{"connected_at_ms": 0, "tunnels": []any{}, "token": "x"},
	} {
		c := dial(t, s, token)
		send(t, c, "frp.status", "", status)
		c.SetReadDeadline(time.Now().Add(time.Second))
		if _, _, err := c.ReadMessage(); !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestTunnelQueriesArePrivateReadOnlyAndStrict(t *testing.T) {
	s, _, secret := testAdmin(t)
	cookie, session := login(t, s, secret)
	for _, path := range []string{"events", "events?node_id=1", "events?region=hk&limit=5", "tunnels/history", "tunnels/history?node_id=1&tunnel=web&window=7d"} {
		url := "/api/admin/v1/" + path
		expectStatus(t, adminRequest(t, s, "GET", url, "", nil, "", nil), 401)
		expectStatus(t, adminRequest(t, s, "GET", url, "", cookie, "", http.Header{"Origin": []string{"https://other.invalid"}}), 403)
		expectStatus(t, adminRequest(t, s, "GET", url, "", cookie, "", nil), 200)
		for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			expectStatus(t, adminRequest(t, s, method, url, "{}", cookie, session.CSRF, nil), 405)
		}
	}
	for _, path := range []string{"tunnels/history?region=HK", "tunnels/history?window=30d", "tunnels/history?window=1h&window=6h",
		"tunnels/history?node_id=x", "tunnels/history?client_key=1", "tunnels/history?tunnel=web", "tunnels/history?region=hk&node_id=1",
		"tunnels/history?node_id=1&tunnel=", "tunnels/history?node_id=1&tunnel=" + strings.Repeat("n", 257),
		"tunnels/history?line=x", "tunnels/history?region=hk&line=x", "tunnels/history?node_id=1&tunnel=web&line=x", "events?node_id=1&line=x",
		"events?cursor=bad", "events?limit=-1", "events?limit=201", "events?tunnel=web", "events?window=1h"} {
		expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/"+path, "", cookie, "", nil), 400)
	}
	r := adminRequest(t, s, "GET", "/api/admin/v1/tunnels/history?window=6h", "", cookie, "", nil)
	data, _ := io.ReadAll(r.Body)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || !slices.Equal(slices.Sorted(maps.Keys(fields)), []string{"generated_at_ms", "points", "step_seconds", "storage"}) || string(fields["points"]) != "[]" || !strings.Contains(string(fields["storage"]), "disabled") {
		t.Fatalf("history when disabled: %s", data)
	}
}

func TestNodesFollowTheConfiguredRegionOrder(t *testing.T) {
	s, _, _ := testAdmin(t)
	for _, region := range []string{"tyo", "gone", "hk"} {
		if _, _, err := s.addNode(region, region); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"香港/1", "香港/4", "东京/2", "gone/3"}
	var public, private []string
	for _, n := range s.snapshot(time.Now()).Nodes {
		public = append(public, n.Region.Name+"/"+n.ID)
	}
	for _, n := range s.adminSnapshot().Nodes {
		private = append(private, n.Region.Name+"/"+n.ID)
	}
	if !slices.Equal(public, want) || !slices.Equal(private, want) {
		t.Fatal(public, private)
	}
}

// While this program is down the nodes go on counting. Their first report
// afterwards makes up for the time in between.
func TestTrafficOfAnOutageIsMadeUp(t *testing.T) {
	cfg, token := p2Config(t)
	report := func(total uint64) *control.Node {
		t.Helper()
		s, err := Start(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		c := dial(t, s, token)
		m := *fixture(t, "report-first").Report.Metrics
		m.NetRXTotal = shared.Field[uint64]{Value: &total, Quality: shared.QualityOK}
		m.NetTXTotal = m.NetRXTotal
		deliver(t, s, c, "report", shared.Report{Metrics: &m})
		if err := s.control.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		n, err := s.control.Get(context.Background(), "1")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	report(1000)
	if n := report(901000); n.TrafficPeriodRXBytes != "900000" || n.TrafficPeriodTXBytes != "900000" {
		t.Fatal(n.TrafficPeriodRXBytes, n.TrafficPeriodTXBytes)
	}
}

// choose stores ports for a line, without the checks of the page.
func choose(t *testing.T, s *Service, line string, ports ...int) {
	t.Helper()
	if err := s.control.ChangeForwards(context.Background(), line, ports, true); err != nil {
		t.Fatal(err)
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.refreshCommitted()
}

// Two entries share the machine behind them. Its trend for a line holds the
// ports of that line alone, but a port both carry cannot be told apart there.
func TestLinesThroughOneMachineHaveTheirOwnTrends(t *testing.T) {
	cfg, token := p2Config(t)
	cfg.Lines = []shared.LineConfig{{Name: "a", Region: "tyo", Hops: []shared.HopConfig{hop(7, "192.0.2.10"), hop(1, "192.0.2.20")}},
		{Name: "b", Region: "tyo", Hops: []shared.HopConfig{hop(8, "192.0.2.11"), hop(1, "192.0.2.20")}}}
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	choose(t, s, "a", 22018, 22038)
	choose(t, s, "b", 22028, 22038)
	c := dial(t, s, token)
	status := func(a, b, both uint64) *shared.FRPStatus {
		list := []shared.Forward{{Port: 22000, Connections: 9, RXBytes: a}, {Port: 22018, Connections: 1, RXBytes: a}, {Port: 22028, Connections: 4, RXBytes: b}, {Port: 22038, RXBytes: both}}
		for i := range list {
			list[i].Target = "192.0.2.2"
		}
		return &shared.FRPStatus{Forwards: list}
	}
	report(t, s, c, status(0, 0, 0))
	time.Sleep(minTunnelInterval)
	report(t, s, c, status(100, 400, 5000))
	flushStore(t, s)
	for line, want := range map[string]string{"a": "5100", "b": "5400"} {
		h, err := s.store.TunnelHistory(context.Background(), store.TunnelScope{Node: "1", Line: line}, time.Now().Add(-time.Minute), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(h.Points, func(p store.TunnelPoint) bool { return p.RXBytes != nil && *p.RXBytes == want }) {
			t.Errorf("line %s: %+v", line, h.Points)
		}
	}
}

// A forwarded port carries bytes that a tunnel at the end of the line counts
// again, so it has figures of its own and is part of no total.
func TestForwardsStayOutOfTheTotals(t *testing.T) {
	cfg, token := p2Config(t)
	cfg.Lines = []shared.LineConfig{{Name: "private-line", Region: "tyo", Hops: []shared.HopConfig{{Node: 1, Addr: "192.0.2.10"}, {Node: 7, Addr: "192.0.2.20"}}},
		{Name: "private-end", Region: "tyo", Addr: "192.0.2.30", Hops: []shared.HopConfig{{Node: 1, Addr: "192.0.2.10"}}}}
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	choose(t, s, "private-line", 22018)
	choose(t, s, "private-end", 22078)
	c := dial(t, s, token)
	// A tunnel may carry the number of a port as its name.
	status := func(rx uint64) *shared.FRPStatus {
		return &shared.FRPStatus{ConnectedAtMS: 5, Tunnels: []shared.Tunnel{tunnel("22018", 1, 10, 10)},
			Forwards: []shared.Forward{{Port: 22018, Target: "192.0.2.20", Connections: 4, RXBytes: rx, TXBytes: 7}, {Port: 22078, Target: "192.0.2.20", Error: "address already in use"}},
			Checks:   []shared.LineCheck{{Target: "192.0.2.20", Port: 22000, SinceMS: 3, LatencyMS: 45}, {Target: "192.0.2.21", Port: 22000}, {Target: "192.0.2.22", Port: 22000, SinceMS: 4, Error: "refused"}}}
	}
	report(t, s, c, status(1000))
	time.Sleep(minTunnelInterval)
	report(t, s, c, status(5000))
	view := s.adminSnapshot()
	frp := view.Nodes[0].FRP
	if len(frp.Forwards) != 2 || len(frp.Tunnels) != 1 || *frp.Tunnels[0].RXRate != 0 {
		t.Fatalf("%+v", frp)
	}
	if v := frp.Forwards[0]; v.Port != 22018 || v.Target != "192.0.2.20" || *v.Connections != "4" || v.RXBytes != "5000" || *v.RXRate <= 0 || *v.TXRate != 0 {
		t.Fatalf("%+v", v)
	}
	if v := frp.Forwards[1]; v.Error != "address already in use" {
		t.Fatalf("%+v", v)
	}
	// One line is up, one has no result yet, one is down.
	if v := frp.Checks; len(v) != 3 || *v[0].LatencyMS != 45 || v[0].SinceMS != 3 || v[1].LatencyMS != nil || v[1].Error != "" || v[2].LatencyMS != nil || v[2].Error != "refused" {
		t.Fatalf("%+v", v)
	}
	if view.Totals.Tunnels != 1 || view.Totals.RXBytes != "10" || *view.Totals.Connections != "1" || *view.Totals.RXRate != 0 {
		t.Fatalf("%+v", view.Totals)
	}
	if len(view.Lines) != 2 || view.Lines[0].Region != "tyo" || view.Lines[0].Addr != "192.0.2.2" || view.Lines[1].Addr != "192.0.2.30" || !slices.Equal(view.Lines[0].Hops, []adminHop{{"1", "192.0.2.10", false}, {"7", "192.0.2.20", false}}) {
		t.Fatalf("%+v", view.Lines)
	}
	// Node 1 stands in front of both lines, but its forwards only lead to the
	// next hop of the first one. The other line has no check either.
	flushStore(t, s)
	history := func(line string) store.TunnelTrend {
		h, err := s.store.TunnelHistory(context.Background(), store.TunnelScope{Node: "1", Line: line}, time.Now().Add(-time.Minute), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	moved, latency := "", 0.0
	for _, p := range history("private-line").Points {
		if p.RXBytes != nil && *p.RXBytes != "0" {
			moved = *p.RXBytes
		}
		if p.LatencyMS != nil {
			latency = *p.LatencyMS
		}
	}
	if moved != "4000" || latency != 45 {
		t.Fatal(moved, latency)
	}
	for _, p := range history("private-end").Points {
		if p.RXBytes != nil || p.LatencyMS != nil {
			t.Fatalf("%+v", p)
		}
	}
	public, _ := json.Marshal(s.snapshot(time.Now()))
	for _, private := range []string{"22018", "192.0.2.", "private-line"} {
		if strings.Contains(string(public), private) {
			t.Fatalf("visitors can see %q", private)
		}
	}
	// Without the node its last figures stay, but nothing speaks of now.
	c.Close()
	eventually(t, func() bool { return !s.adminSnapshot().Nodes[0].FRP.Live })
	if v := s.adminSnapshot().Nodes[0].FRP.Forwards[0]; v.RXBytes != "5000" || v.Connections != nil || v.RXRate != nil {
		t.Fatalf("%+v", v)
	}
}
