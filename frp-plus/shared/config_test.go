package shared

import (
	"strings"
	"testing"
)

func testRegions() []RegionConfig {
	return []RegionConfig{{ID: "hk", Number: 1, Name: "香港", ServerAddr: "hk.example.invalid", ServerPort: 9737, Token: "secret"}}
}

func TestRegionConfiguration(t *testing.T) {
	valid := MonitorConfig{DatabaseFile: "control.sqlite", Regions: testRegions()}
	if err := valid.Complete(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*MonitorConfig){
		"no region":        func(c *MonitorConfig) { c.Regions = nil },
		"no id":            func(c *MonitorConfig) { c.Regions[0].ID = "" },
		"upper-case id":    func(c *MonitorConfig) { c.Regions[0].ID = "HK" },
		"no number":        func(c *MonitorConfig) { c.Regions[0].Number = 0 },
		"two-digit number": func(c *MonitorConfig) { c.Regions[0].Number = 10 },
		"no name":          func(c *MonitorConfig) { c.Regions[0].Name = "" },
		"padded name":      func(c *MonitorConfig) { c.Regions[0].Name = " 香港" },
		"port in address":  func(c *MonitorConfig) { c.Regions[0].ServerAddr = "hk.example.invalid:9737" },
		"URL as address":   func(c *MonitorConfig) { c.Regions[0].ServerAddr = "https://hk.example.invalid" },
		"quote in address": func(c *MonitorConfig) { c.Regions[0].ServerAddr = "hk\"x" },
		"no port":          func(c *MonitorConfig) { c.Regions[0].ServerPort = 0 },
		"no token":         func(c *MonitorConfig) { c.Regions[0].Token = "" },
		"two-line token":   func(c *MonitorConfig) { c.Regions[0].Token = "a\nb" },
		"same id": func(c *MonitorConfig) {
			r := c.Regions[0]
			r.Name, r.Number = "other", 2
			c.Regions = append(c.Regions, r)
		},
		"same name": func(c *MonitorConfig) {
			r := c.Regions[0]
			r.ID, r.Number = "other", 2
			c.Regions = append(c.Regions, r)
		},
		"same number": func(c *MonitorConfig) {
			r := c.Regions[0]
			r.ID, r.Name = "other", "other"
			c.Regions = append(c.Regions, r)
		},
		"unknown timezone": func(c *MonitorConfig) { c.Timezone = "Mars/Base" },
		"machine timezone": func(c *MonitorConfig) { c.Timezone = "Local" },
		"slow reports":     func(c *MonitorConfig) { c.ReportIntervalSeconds = 61 },
	} {
		c := valid
		c.Regions = testRegions()
		change(&c)
		if c.Validate() == nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, address := range []string{"192.0.2.1", "2001:db8::1", "hk"} {
		c := valid
		c.Regions = testRegions()
		c.Regions[0].ServerAddr = address
		if err := c.Validate(); err != nil {
			t.Errorf("refused %s: %v", address, err)
		}
	}
}

func TestMonitorConfigurationBoundary(t *testing.T) {
	a := AgentConfig{Enabled: true, Endpoint: "wss://monitor.example.invalid/agent/v1/ws", Token: strings.Repeat("A", 43)}
	if err := a.Complete(); err != nil {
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
	m := MonitorConfig{DatabaseFile: "control.sqlite", Regions: testRegions()}
	if err := m.Complete(); err != nil || m.BindAddr != "127.0.0.1" || m.BindPort != 7402 || m.ReportIntervalSeconds != 5 || m.Timezone != "Asia/Shanghai" {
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
		BindAddr: "127.0.0.1", BindPort: 7402, Timezone: "UTC", Regions: testRegions(),
		DatabaseFile: "control.sqlite", ReportIntervalSeconds: 1,
		GitHubClientID: "client", GitHubClientSecret: "example-secret",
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

// The files hold the credentials themselves, so a bad one is found by verify
// and not only by the first connection.
func TestCredentialValues(t *testing.T) {
	a := AgentConfig{Enabled: true, Endpoint: "wss://monitor.example.invalid/agent/v1/ws"}
	for value, valid := range map[string]bool{
		strings.Repeat("A", 43): true, strings.Repeat("A", 42): false, "": false,
		strings.Repeat("A", 42) + "=": false, strings.Repeat("A", 43) + "\n": false, strings.Repeat("A", 400): false,
	} {
		a.Token = value
		if err := a.Validate(); (err == nil) != valid {
			t.Errorf("token of %d bytes: %v", len(value), err)
		}
	}
	m := MonitorConfig{
		BindAddr: "127.0.0.1", BindPort: 7402, Timezone: "UTC", Regions: testRegions(), DatabaseFile: "control.sqlite", ReportIntervalSeconds: 1,
		GitHubClientID: "client", GitHubCallbackURL: "https://admin.example.invalid/api/admin/v1/auth/github/callback", GitHubAdminIDs: []int64{42},
	}
	for value, valid := range map[string]bool{
		"12345678": true, strings.Repeat("a", 256): true, "": false, "1234567": false, strings.Repeat("a", 257): false,
		"abcd efgh": false, "abcdefgh\n": false, "abcd\tefgh": false,
	} {
		m.GitHubClientSecret = value
		if err := m.Validate(); (err == nil) != valid {
			t.Errorf("client secret of %d bytes: %v", len(value), err)
		}
	}
}

func TestHistoryConfiguration(t *testing.T) {
	c := MonitorConfig{Regions: testRegions(), DatabaseFile: "control.sqlite", HistoryDataPath: "history"}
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

func TestAdminIDListBounds(t *testing.T) {
	m := MonitorConfig{BindAddr: "127.0.0.1", BindPort: 7402, Timezone: "UTC", Regions: testRegions(), DatabaseFile: "control.sqlite", ReportIntervalSeconds: 1}
	if err := m.Validate(); err != nil {
		t.Fatal("OAuth is optional", err)
	}
	m.GitHubClientID = "example"
	m.GitHubClientSecret = "example-secret"
	m.GitHubCallbackURL = "https://admin.example.invalid/api/admin/v1/auth/github/callback"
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
