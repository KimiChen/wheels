package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// Actual Handler/authentication, SQLite and VictoriaMetrics. The registry and
// its counters are seeded; this test does not claim native forwarding.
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
	secret := filepath.Join(filepath.Dir(cfg.DatabaseFile), "github.secret")
	if err := os.WriteFile(secret, []byte("synthetic-oauth-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.GitHubClientID, cfg.GitHubClientSecretFile = "synthetic-client", secret
	cfg.GitHubCallbackURL = "http://127.0.0.1:1/api/admin/v1/auth/github/callback"
	cfg.GitHubAdminIDs = []int64{42}
	cfg.HistoryDataPath = filepath.Join(filepath.Dir(cfg.DatabaseFile), "history")
	// A machine registers through the install command the page generates, and
	// the registration answer needs the token of the frps in this process.
	cfg.FRPTokenFile = filepath.Join(filepath.Dir(cfg.DatabaseFile), "frp.token")
	if err := os.WriteFile(cfg.FRPTokenFile, []byte("synthetic-frp-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.RetentionDays = 7
	value := func(v string) *string { return &v }
	now := time.Now()
	counters := shared.ProxyCounters{Quality: "ok", ConnectionsQuality: "ok", Epoch: "11111111-1111-4111-8111-111111111111", Connections: value("1")}
	registered := now.Add(-12 * time.Minute).UnixMilli()

	port := uint16(18080)
	provider := func() shared.ServerSnapshot {
		at := time.Now()
		c := counters
		c.RXBytes = value(strconv.FormatInt(2840000+at.Sub(now).Milliseconds()*5, 10))
		c.TXBytes = value(strconv.FormatInt(950000+at.Sub(now).Milliseconds(), 10))
		return shared.ServerSnapshot{
			State: "ready", GeneratedAt: at, ServerID: cfg.ServerID, StartedAtMS: now.Add(-time.Hour).UnixMilli(), BindAddr: "127.0.0.1", BindPort: 7000,
			Clients: []shared.ServerClient{
				{User: "demo", ClientID: "fixture-client", RawClientID: value("fixture-client"), Online: true, ConnectedAtMS: now.Add(-30 * time.Minute).UnixMilli(), IP: "192.0.2.2", Hostname: "test-host", WireProtocol: "tcp"},
				{ClientID: "temporary-client", ConnectedAtMS: now.Add(-5 * time.Minute).UnixMilli(), DisconnectedAtMS: now.Add(-4 * time.Minute).UnixMilli()},
			},
			Proxies: []shared.ServerProxy{
				{User: "demo", ClientID: "fixture-client", Name: "browser-tcp", Type: "tcp", InstanceID: "33333333-3333-4333-8333-333333333333", CreatedAtMS: registered, Counters: c, Endpoints: []shared.FRPEndpoint{{Kind: "tcp", Source: "observed", Host: "127.0.0.1", Port: &port}}},
			},
			Events: []shared.ClientEvent{
				{Sequence: 1, ClientID: "temporary-client", Temporary: true, Online: true, OccurredAtMS: now.Add(-5 * time.Minute).UnixMilli()},
				{Sequence: 2, ClientID: "temporary-client", Temporary: true, Online: false, OccurredAtMS: now.Add(-4 * time.Minute).UnixMilli()},
				{Sequence: 3, User: "demo", ClientID: "fixture-client", Online: true, OccurredAtMS: now.Add(-30 * time.Minute).UnixMilli()},
			},
		}
	}
	s, err := Start(context.Background(), cfg, provider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.cfg.GitHubCallbackURL = "http://" + s.Address() + "/api/admin/v1/auth/github/callback"
	s.admin.github.callback, s.admin.github.client = s.cfg.GitHubCallbackURL, githubFixtureClient("operator")
	cookie, _ := login(t, s, "github-test")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if s.store == nil {
		t.Fatal("cannot seed real trend store")
	}
	key := shared.ClientKey(cfg.ServerID, "demo", "fixture-client", false)
	for i := 0; i < 6; i++ {
		at := now.Add(-time.Duration(6-i) * time.Minute)
		rx, tx := float64(240+i*45), float64(100+i*20)
		t0 := shared.ServerTotals{Connections: value(strconv.Itoa(i)), Proxies: 1, Counted: 1, Rated: 1, RXRate: &rx, TXRate: &tx}
		for _, scope := range [][2]string{{"", ""}, {key, ""}, {key, "browser-tcp"}} {
			if !s.store.AcceptFRPSTotals(cfg.ServerID, scope[0], scope[1], at, time.Second, t0, 1) {
				t.Fatal("cannot seed trends")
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
	t.Log("FRP registry, three levels of trends, credentials and session cleanup passed")
}
