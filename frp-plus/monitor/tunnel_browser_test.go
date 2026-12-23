package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/store"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// Actual handlers, authentication, SQLite, VictoriaMetrics and agent connection.
// The tunnels and their counters are made up; forwarding is tested with the
// agent.
func TestTunnelBrowserEndToEnd(t *testing.T) {
	helper, node := os.Getenv("FRP_TUNNEL_BROWSER_HELPER"), os.Getenv("FRP_BROWSER_NODE")
	if helper == "" || node == "" {
		t.Skip("tunnel browser requires helper and Node")
	}
	for _, path := range []string{helper, node} {
		info, err := os.Stat(path)
		if !filepath.IsAbs(path) || err != nil || !info.Mode().IsRegular() {
			t.Fatal("browser paths must be absolute regular files")
		}
	}
	token := randomToken()
	cfg := testControlConfig(t, "Tunnel browser fixture", token)
	cfg.GitHubClientID, cfg.GitHubClientSecret = "synthetic-client", "synthetic-oauth-secret"
	cfg.GitHubCallbackURL = "http://127.0.0.1:1/api/admin/v1/auth/github/callback"
	cfg.GitHubAdminIDs = []int64{42}
	cfg.ShadowsocksPassword = strings.Repeat("B", 43) + "="
	// The connected node is the only hop of one line and the last of another,
	// whose first hop is gone.
	cfg.Lines = []shared.LineConfig{
		{Name: "Short line", Region: "tyo", Hops: []shared.HopConfig{{Node: 1, Addr: "192.0.2.10"}}},
		{Name: "Long line", Region: "hk", Hops: []shared.HopConfig{{Node: 2, Addr: "192.0.2.20"}, {Node: 1, Addr: "192.0.2.10"}}},
	}
	cfg.HistoryDataPath = filepath.Join(filepath.Dir(cfg.DatabaseFile), "history")
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.cfg.GitHubCallbackURL = "http://" + s.Address() + "/api/admin/v1/auth/github/callback"
	s.admin.github.callback, s.admin.github.client = s.cfg.GitHubCallbackURL, githubFixtureClient("operator")
	cookie, _ := login(t, s, "github-test")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// A second node, in the other region, was seen once and is gone.
	_, goneToken, err := s.addNode("tyo", "Gone node")
	if err != nil {
		t.Fatal(err)
	}
	gone := dial(t, s, goneToken)
	send(t, gone, "frp.status", "", shared.FRPStatus{ConnectedAtMS: 1, Tunnels: []shared.Tunnel{{Name: "left-behind", Type: "tcp", State: shared.TunnelRunning, RemoteAddr: ":22025", Connections: new(uint64), RXBytes: 4096}}})
	send(t, gone, "report", "", fixture(t, "report-first").Report)
	eventually(t, func() bool { return s.adminSnapshot().Totals.Tunnels == 1 })
	gone.Close()

	now := time.Now()
	for i := range 6 {
		at := now.Add(-time.Duration(6-i) * time.Minute)
		v := store.TunnelSample{At: at, Elapsed: time.Second, RX: float64(240 + i*45), TX: float64(100 + i*20), Connections: float64(i)}
		for _, scope := range []store.TunnelScope{{}, {Region: "hk"}, {Node: "1"}, {Node: "1", Tunnel: "browser-tcp"}} {
			if !s.store.AcceptTunnels(scope, v) {
				t.Fatal("cannot seed trends")
			}
		}
	}
	// The short line was down for a minute, five minutes ago.
	for i := range 60 {
		at := now.Add(-time.Duration(60-i) * 10 * time.Second)
		check := &store.LineCheck{LatencyMS: int64(40 + i%7)}
		if i >= 30 && i < 37 {
			check = &store.LineCheck{DownSinceMS: now.Add(-5 * time.Minute).UnixMilli()}
		}
		if !s.store.AcceptTunnels(store.TunnelScope{Node: "1", Line: "Short line"}, store.TunnelSample{At: at, Elapsed: 10 * time.Second, RX: 50000, TX: 90000, Connections: 2, Check: check}) {
			t.Fatal("cannot seed the line")
		}
	}
	if err = s.store.Flush(ctx); err != nil {
		t.Fatal("history fixture flush failed")
	}
	// The first node reports once a second over the real connection.
	// Like the real program it does what it is told and reports the ports.
	c, hello := greet(t, s, token)
	_ = c.SetReadDeadline(time.Time{})
	var list atomic.Pointer[shared.ForwardList]
	list.Store(&hello.Forwards)
	go func() {
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			told, err := shared.DecodeForwards(data)
			if err != nil {
				return
			}
			list.Store(&told)
		}
	}()
	metrics := fixture(t, "report-first").Report
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for i := uint64(0); ctx.Err() == nil; i++ {
			status := shared.FRPStatus{ConnectedAtMS: now.Add(-30 * time.Minute).UnixMilli(), Tunnels: []shared.Tunnel{
				{Name: "broken", Type: "tcp", State: shared.TunnelFailed, Error: "port already used", Connections: new(uint64)},
				tunnel("browser-tcp", 2, 2840000+i*5000, 950000+i*1000),
				{Name: "dns", Type: "udp", State: shared.TunnelRunning, RemoteAddr: ":21018", RXBytes: 10},
			}}
			for _, f := range *list.Load() {
				for _, port := range f.Ports {
					status.Forwards = append(status.Forwards, shared.Forward{Port: port, Target: f.Target, Connections: 2, RXBytes: 1048576 + i*500000, TXBytes: 2097152})
				}
				status.Checks = append(status.Checks, shared.LineCheck{Target: f.Target, Port: f.Check, SinceMS: now.Add(-10 * time.Minute).UnixMilli(), LatencyMS: 45})
			}
			slices.SortFunc(status.Forwards, func(a, b shared.Forward) int { return a.Port - b.Port })
			for _, frame := range []struct {
				method string
				params any
			}{{"frp.status", status}, {"report", metrics}} {
				_ = c.SetWriteDeadline(time.Now().Add(3 * time.Second))
				if c.WriteJSON(map[string]any{"jsonrpc": "2.0", "method": frame.method, "params": frame.params}) != nil {
					return
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	defer func() { cancel(); c.Close(); <-stopped }()
	input, err := json.Marshal(map[string]any{"url": "http://" + s.Address(), "cookie": map[string]string{"name": cookie.Name, "value": cookie.Value}})
	if err != nil {
		t.Fatal("cannot encode private browser fixture")
	}
	root := t.TempDir()
	command := exec.CommandContext(ctx, node, helper)
	command.Dir, command.Stdin = root, bytes.NewReader(input)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "TMPDIR=" + root, "LANG=C", "LC_ALL=C", "PLAYWRIGHT_MODULE=" + os.Getenv("PLAYWRIGHT_MODULE"), "BROWSER_EXECUTABLE=" + os.Getenv("BROWSER_EXECUTABLE")}
	output, runErr := command.CombinedOutput()
	var report struct {
		OK    bool   `json:"ok"`
		Stage string `json:"stage"`
	}
	if len(output) > 1024 || json.Unmarshal(output, &report) != nil || !regexp.MustCompile(`^[a-z_]{1,64}$`).MatchString(report.Stage) {
		t.Fatal("tunnel browser returned no bounded safe report")
	}
	if runErr != nil || !report.OK {
		t.Fatalf("tunnel browser failed at safe stage %q", report.Stage)
	}
	t.Log("four levels of tunnels and trends, regions, credentials and session cleanup passed")
}
