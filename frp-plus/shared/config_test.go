package shared

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRetiredStoreRequiresExit(t *testing.T) {
	var cfg AgentConfig
	if err := json.Unmarshal([]byte(`{"configManagement":{"enabled":true,"root":"old"}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Complete() == nil || cfg.Validate() == nil {
		t.Fatal("old managed configuration was silently accepted")
	}
	cfg.LegacyStore.Enabled = false
	if err := cfg.Complete(); err != nil {
		t.Fatal(err)
	}
}

func TestMonitorConfigurationBoundary(t *testing.T) {
	a := AgentConfig{Enabled: true, Endpoint: "wss://monitor.example.invalid/agent/v1/ws", TokenFile: "token"}
	if err := a.Complete(); err != nil || a.IntervalSeconds != 1 {
		t.Fatalf("defaults: %v", err)
	}
	for _, endpoint := range []string{"ws://monitor.example.invalid/agent/v1/ws", "ws://localhost/agent/v1/ws", "wss://user:secret@monitor.example.invalid/agent/v1/ws", "wss://monitor.example.invalid/agent/v1/ws?token=secret", "wss://monitor.example.invalid/other", "wss://monitor.example.invalid:0/agent/v1/ws"} {
		c := a
		c.Endpoint = endpoint
		c.AllowInsecureLoopback = true
		if c.Validate() == nil {
			t.Errorf("accepted forbidden endpoint %s", endpoint)
		}
	}
	a.Endpoint = "ws://127.0.0.1:7401/agent/v1/ws"
	if a.Validate() == nil {
		t.Fatal("plain loopback needs opt-in")
	}
	a.AllowInsecureLoopback = true
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	m := MonitorConfig{Enabled: true, DatabaseFile: "control.sqlite"}
	if err := m.Complete(); err != nil || m.BindAddr != "127.0.0.1" || m.BindPort != 7401 {
		t.Fatalf("defaults: %v", err)
	}
	for _, port := range []int{0, 65536} {
		c := m
		c.BindPort = port
		if c.Validate() == nil {
			t.Errorf("accepted bind port %d", port)
		}
	}
	m.BindAddr = "0.0.0.0"
	if m.Validate() == nil {
		t.Fatal("public plaintext listener accepted")
	}
	m.CertFile = "cert.pem"
	m.KeyFile = "key.pem"
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	m.KeyFile = ""
	if m.Validate() == nil {
		t.Fatal("partial TLS config accepted")
	}
}

func TestGitHubCallbackValidation(t *testing.T) {
	m := MonitorConfig{
		Enabled: true, BindAddr: "127.0.0.1", BindPort: 7401, ServerID: "default",
		DatabaseFile: "control.sqlite", ReportIntervalSeconds: 1,
		GitHubClientID: "client", GitHubClientSecretFile: "secret",
		GitHubCallbackURL: "https://monitor.example.invalid/api/admin/v1/auth/github/callback",
		GitHubAdminIDs:    []int64{42},
	}
	for _, callback := range []string{
		m.GitHubCallbackURL,
		"https://monitor.example.invalid:8443/api/admin/v1/auth/github/callback",
		"http://127.0.0.1:8080/api/admin/v1/auth/github/callback",
	} {
		m.GitHubCallbackURL = callback
		if err := m.Validate(); err != nil {
			t.Errorf("rejected valid callback %s: %v", callback, err)
		}
	}
	for _, callback := range []string{
		"https://monitor.example.invalid:0/api/admin/v1/auth/github/callback",
		"https://monitor.example.invalid:65536/api/admin/v1/auth/github/callback",
		"https://" + strings.Repeat("a", 4096) + ".invalid/api/admin/v1/auth/github/callback",
	} {
		m.GitHubCallbackURL = callback
		if m.Validate() == nil {
			t.Errorf("accepted forbidden callback %s", callback)
		}
	}
}

func TestHistoryConfiguration(t *testing.T) {
	c := MonitorConfig{Enabled: true, DatabaseFile: "control.sqlite", HistoryDataPath: "history"}
	if err := c.Complete(); err != nil || c.RetentionDays != 7 {
		t.Fatalf("history defaults: %v", err)
	}
	for _, days := range []int{-1, 0, 366} {
		c.RetentionDays = days
		if c.Validate() == nil {
			t.Fatalf("accepted retention %d", days)
		}
	}
	c.RetentionDays = 7
	c.HistoryDataPath = ""
	if err := c.Validate(); err != nil {
		t.Fatal("empty history path must disable history", err)
	}
	c.HistoryDataPath = "invalid\x00path"
	if c.Validate() == nil {
		t.Fatal("accepted invalid history path")
	}
}

func TestNumericAdminIDsNeverFallBackToLogins(t *testing.T) {
	m := MonitorConfig{Enabled: true, BindAddr: "127.0.0.1", BindPort: 7401, ServerID: "test", DatabaseFile: "control.sqlite", ReportIntervalSeconds: 1, LegacyAdminUsers: []string{}}
	if err := m.Validate(); err != nil {
		t.Fatal("disabled OAuth from legacy generator", err)
	}
	m.LegacyAdminUsers = []string{"previous-login"}
	if m.Validate() == nil {
		t.Fatal("legacy account names cannot enable login")
	}
	m.GitHubClientID = "example"
	m.GitHubClientSecretFile = "secret"
	m.GitHubCallbackURL = "https://admin.example.invalid/api/admin/v1/auth/github/callback"
	m.GitHubAdminIDs = []int64{42}
	if m.Validate() == nil {
		t.Fatal("mixed administrator formats were accepted")
	}
	m.LegacyAdminUsers = nil
	for _, ids := range [][]int64{nil, {0}, {-1}, {42, 42}, make([]int64, 33)} {
		m.GitHubAdminIDs = ids
		if m.Validate() == nil {
			t.Fatal("invalid ID list accepted")
		}
	}
	m.GitHubAdminIDs = []int64{42, 9007199254740993}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
}
