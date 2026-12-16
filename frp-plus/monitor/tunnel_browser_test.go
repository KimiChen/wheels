package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// Actual Handler/authentication, SQLite and VictoriaMetrics. Native lifecycle
// and counter samples are seeded; this test does not claim native forwarding.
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
	token, _ := randomToken()
	cfg := testControlConfig(t, "Tunnel browser fixture", token)
	secret := filepath.Join(filepath.Dir(cfg.DatabaseFile), "github.secret")
	if err := os.WriteFile(secret, []byte("synthetic-oauth-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.GitHubClientID, cfg.GitHubClientSecretFile = "synthetic-client", secret
	cfg.GitHubCallbackURL = "http://127.0.0.1:1/api/admin/v1/auth/github/callback"
	cfg.GitHubAdminIDs = []int64{42}
	cfg.HistoryDataPath = filepath.Join(filepath.Dir(cfg.DatabaseFile), "history")
	cfg.RetentionDays = 7
	value := func(v string) *string { return &v }
	now := time.Now()
	epoch := "11111111-1111-4111-8111-111111111111"
	old := shared.TunnelObject{InstanceID: "22222222-2222-4222-8222-222222222222", Identity: shared.TunnelIdentity{ServerID: "example", User: "demo", RawClientID: value("fixture-client"), RawName: "browser-tcp", Kind: "proxy", Protocol: "tcp", Quality: "stable"}, State: shared.TunnelState{Status: "registered", LocalState: "unknown", RemoteState: "unknown", P2PState: "unknown", FallbackState: "unknown"}, Counters: shared.TunnelCounters{Quality: "ok", ConnectionsQuality: "ok", Epoch: epoch, Accounting: "stream_io", ByteScope: "forwarded_stream", Connections: value("1"), RXBytes: value("100"), TXBytes: value("50")}, CreatedAtMS: now.Add(-25 * time.Minute).UnixMilli()}
	closed := old
	closed.State.Status, closed.Counters.Connections = "closed", value("0")
	closedAt := now.Add(-13 * time.Minute).UnixMilli()
	closed.ClosedAtMS = &closedAt
	current := old
	current.InstanceID, current.CreatedAtMS = "33333333-3333-4333-8333-333333333333", now.Add(-12*time.Minute).UnixMilli()

	port := uint16(18080)
	provider := func() shared.ServerSnapshot {
		at := time.Now()
		c := current.Counters
		c.RXBytes = value(strconv.FormatInt(2840000+at.Sub(now).Milliseconds()*5, 10))
		c.TXBytes = value(strconv.FormatInt(950000+at.Sub(now).Milliseconds(), 10))
		return shared.ServerSnapshot{
			State: "ready", GeneratedAt: at, ServerID: cfg.ServerID, StartedAtMS: now.Add(-time.Hour).UnixMilli(), BindAddr: "127.0.0.1", BindPort: 7000,
			Clients: []shared.ServerClient{
				{User: "demo", ClientID: "fixture-client", RawClientID: value("fixture-client"), Online: true, ConnectedAtMS: now.Add(-30 * time.Minute).UnixMilli(), IP: "192.0.2.2", Hostname: "test-host", WireProtocol: "tcp"},
				{ClientID: "temporary-client", ConnectedAtMS: now.Add(-5 * time.Minute).UnixMilli(), DisconnectedAtMS: now.Add(-4 * time.Minute).UnixMilli()},
			},
			Proxies: []shared.ServerProxy{
				{User: "demo", ClientID: "fixture-client", Name: "browser-tcp", Type: "tcp", InstanceID: current.InstanceID, Online: true, CreatedAtMS: current.CreatedAtMS, Counters: c, Endpoints: []shared.FRPEndpoint{{Kind: "tcp", Source: "observed", Host: "127.0.0.1", Port: &port}}},
			},
			Events: []shared.ClientEvent{
				{Sequence: 1, ClientID: "temporary-client", Temporary: true, Online: true, OccurredAtMS: now.Add(-5 * time.Minute).UnixMilli()},
				{Sequence: 2, ClientID: "temporary-client", Temporary: true, Online: false, OccurredAtMS: now.Add(-4 * time.Minute).UnixMilli()},
				{Sequence: 3, User: "demo", ClientID: "fixture-client", Online: true, OccurredAtMS: now.Add(-30 * time.Minute).UnixMilli()},
			},
		}
	}
	initial := shared.TunnelSnapshot{
		State: "ready", Source: "server", ProcessEpoch: epoch, CollectedAtMS: now.UnixMilli(),
		FirstSequence: "1", LastSequence: "3", DroppedEvents: "0",
		Objects: []shared.TunnelObject{closed, current},
		Events: []shared.TunnelEvent{
			{Sequence: "1", TimeBasis: "native", OccurredAtMS: old.CreatedAtMS, Code: "registered", Object: old},
			{Sequence: "2", TimeBasis: "native", OccurredAtMS: closedAt, Code: "closed", Object: closed},
			{Sequence: "3", TimeBasis: "native", OccurredAtMS: current.CreatedAtMS, Code: "registered", Object: current},
		},
	}
	instanceProvider := func() shared.TunnelSnapshot {
		v := initial
		sample := provider()
		active := current
		active.Counters = sample.Proxies[0].Counters
		v.CollectedAtMS = sample.GeneratedAt.UnixMilli()
		v.Objects = []shared.TunnelObject{closed, active}
		return v
	}
	s, err := StartWithTunnelProvider(context.Background(), cfg, provider, instanceProvider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.cfg.GitHubCallbackURL = "http://" + s.Address() + "/api/admin/v1/auth/github/callback"
	s.admin.github.callback, s.admin.github.client = s.cfg.GitHubCallbackURL, githubFixtureClient("operator")
	cookie, _ := login(t, s, "github-test")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	batch := control.TunnelBatch{CollectorEpoch: s.tunnelHistory.collector, ReceivedAtMS: now.UnixMilli(), Snapshot: initial}
	var mappings []control.TunnelMapping
	for tries := 0; tries < 20; tries++ {
		mappings, err = s.control.IngestTunnels(ctx, batch)
		if !errors.Is(err, control.ErrTunnelBusy) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil || len(mappings) != 2 || s.store == nil {
		t.Fatal("cannot seed real tunnel stores", err)
	}
	for _, mapping := range mappings {
		for index := 0; index < 300; index++ {
			c := old.Counters
			c.RXBytes, c.TXBytes = value(strconv.Itoa(100+index*index*30+index*100)), value(strconv.Itoa(50+index*index*10+index*50))
			at := now.Add(time.Duration(-660+index*2) * time.Second)
			if mapping.NativeInstanceID == old.InstanceID {
				at = at.Add(-13 * time.Minute)
			}
			if !s.store.AcceptTunnel(mapping.InstanceID, at, c) {
				t.Fatal("history fixture was rejected")
			}
		}
	}
	for i := 0; i < 6; i++ {
		at := now.Add(-time.Duration(6-i) * time.Minute)
		rx, tx := float64(240+i*45), float64(100+i*20)
		t0 := shared.ServerTotals{Connections: value(strconv.Itoa(i)), Proxies: 1, Counted: 1, Rated: 1, RXRate: &rx, TXRate: &tx}
		for _, key := range []string{"", shared.ClientKey(cfg.ServerID, "demo", "fixture-client", false)} {
			if !s.store.AcceptFRPSTotals(cfg.ServerID, key, at, time.Second, t0, 1) {
				t.Fatal("cannot seed aggregate trends")
			}
		}
	}
	if err = s.store.Flush(ctx); err != nil {
		t.Fatal("history fixture flush failed")
	}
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
	t.Log("FRP registry, instance trends, probes, credentials and session cleanup passed")
}
