package shared

import (
	"reflect"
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
		"id of the relays": func(c *MonitorConfig) { c.Regions[0].ID = RelayRegion },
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

func TestShadowsocksPassword(t *testing.T) {
	good := strings.Repeat("A", 43) + "="
	for value, valid := range map[string]bool{
		"": true, good: true, strings.Repeat("A", 22) + "==": false, strings.Repeat("A", 43): false,
		good + "\n": false, "<openssl rand -base64 32>": false,
	} {
		m := MonitorConfig{DatabaseFile: "control.sqlite", Regions: testRegions(), ShadowsocksPassword: value}
		err := m.Complete()
		if (err == nil) != valid {
			t.Errorf("%q: %v", value, err)
		}
		if err != nil && strings.Contains(err.Error(), value) {
			t.Error("the error repeats the key")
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

func TestLineConfiguration(t *testing.T) {
	config := func(change func(*LineConfig)) MonitorConfig {
		line := LineConfig{Name: "专线", Region: "hk", Hops: []HopConfig{{Node: 8, Addr: "192.0.2.10"}, {Node: 9, Addr: "ix.example.invalid"}}}
		change(&line)
		c := MonitorConfig{DatabaseFile: "control.sqlite", Regions: testRegions(), Lines: []LineConfig{line}}
		c.Regions[0].ServerPort = 21000
		_ = c.Complete()
		return c
	}
	for _, addr := range []string{"", "192.0.2.30"} {
		if err := config(func(l *LineConfig) { l.Addr = addr }).Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for name, change := range map[string]func(*LineConfig){
		"no name":         func(l *LineConfig) { l.Name = "" },
		"two-line name":   func(l *LineConfig) { l.Name = "a\nb" },
		"unknown region":  func(l *LineConfig) { l.Region = "tyo" },
		"no hop":          func(l *LineConfig) { l.Hops = nil },
		"no node":         func(l *LineConfig) { l.Hops[0].Node = 0 },
		"port at the end": func(l *LineConfig) { l.Addr = "192.0.2.30:9737" },
		"node twice":      func(l *LineConfig) { l.Hops[0].Node = 9 },
		"no address":      func(l *LineConfig) { l.Hops[1].Addr = "" },
		"port in address": func(l *LineConfig) { l.Hops[1].Addr = "192.0.2.20:22018" },
	} {
		if config(change).Validate() == nil {
			t.Errorf("accepted %s", name)
		}
	}
	twice := config(func(*LineConfig) {})
	if twice.Lines = append(twice.Lines, twice.Lines[0]); twice.Validate() == nil {
		t.Error("accepted two lines of one name")
	}
	outside := config(func(*LineConfig) {})
	if outside.Regions[0].ServerPort = 9737; outside.Validate() == nil {
		t.Error("accepted a control port the hops may not pass on")
	}
	// Behind the first hop a region has one way on. At the first hop the ports
	// decide, one by one.
	second := func(change func(*LineConfig)) error {
		c := config(func(*LineConfig) {})
		c.Lines = append(c.Lines, config(func(l *LineConfig) { l.Name = "备用"; change(l) }).Lines[0])
		return c.Validate()
	}
	if err := second(func(l *LineConfig) { l.Hops[0] = HopConfig{Node: 10, Addr: "192.0.2.11"} }); err != nil {
		t.Error("refused two entries to one machine:", err)
	}
	if err := second(func(l *LineConfig) { l.Hops[1] = HopConfig{Node: 11, Addr: "192.0.2.21"} }); err != nil {
		t.Error("refused two ways from one entry:", err)
	}
	if second(func(l *LineConfig) { l.Addr = "192.0.2.30" }) == nil {
		t.Error("accepted a machine that passes one region on to two places")
	}
}

func TestForwardingConfiguration(t *testing.T) {
	for name, test := range map[string]struct {
		config *ForwardingConfig
		ok     bool
	}{
		"none":           {nil, true},
		"file":           {&ForwardingConfig{File: "/private/state/forwards.json"}, true},
		"listen":         {&ForwardingConfig{File: "/private/state/forwards.json", Listen: "2001:db8::1"}, true},
		"no file":        {&ForwardingConfig{}, false},
		"name to listen": {&ForwardingConfig{File: "/private/state/forwards.json", Listen: "localhost"}, false},
	} {
		c := AgentConfig{Enabled: true, Endpoint: "wss://monitor.example.invalid/agent/v1/ws", Token: strings.Repeat("A", 43), Forwarding: test.config}
		if err := c.Validate(); (err == nil) != test.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// verify and the start judge the setting alike: the collector parses it the same
// way, and without the collector a node is offline for good.
func TestInterfacesAreCheckedWithTheConfiguration(t *testing.T) {
	for spec, ok := range map[string]bool{
		"": true, "eth0": true, " eth0, ,-wan ,en7": true, "eth0.100,br-lan": true, "not-there": true,
		"bad iface": false, "eth0,-": false, "--eth0": false, "eth0:1": false, "../eth0": false, strings.Repeat("a", 16): false, strings.Repeat("eth0,", 1000): false,
	} {
		c := AgentConfig{Enabled: true, Endpoint: "wss://monitor.example.invalid/agent/v1/ws", Token: strings.Repeat("A", 43), Iface: spec}
		if err := c.Validate(); (err == nil) != ok {
			t.Errorf("%q: %v", spec, err)
		}
	}
	list, err := ParseInterfaces(" eth0, ,-wan ,en7")
	if err != nil || list.Spec != "eth0,-wan,en7" || !reflect.DeepEqual([]map[string]bool{list.Only, list.Exclude}, []map[string]bool{{"eth0": true, "en7": true}, {"wan": true}}) {
		t.Fatal(list, err)
	}
}

// What a monitor sends decides which ports a machine opens to everybody.
func TestForwardList(t *testing.T) {
	many := make([]int, MaxForwards+1)
	for i := range many {
		many[i] = 24000 + i
	}
	for name, test := range map[string]struct {
		list ForwardList
		ok   bool
	}{
		"none":              {nil, true},
		"two hops":          {ForwardList{{Target: "192.0.2.20", Ports: []int{22018, 22078}, Check: 22000}, {Target: "ix.example.invalid", Ports: []int{24000, 24018}, Check: 24000}}, true},
		"only watched":      {ForwardList{{Target: "192.0.2.20", Check: 29000}}, true},
		"all it can":        {ForwardList{{Target: "2001:db8::1", Ports: many[1:], Check: 24000}}, true},
		"too many":          {ForwardList{{Target: "192.0.2.20", Ports: many, Check: 24000}}, false},
		"no target":         {ForwardList{{Ports: []int{24018}, Check: 24000}}, false},
		"port in target":    {ForwardList{{Target: "192.0.2.20:1", Ports: []int{24018}, Check: 24000}}, false},
		"port of a service": {ForwardList{{Target: "192.0.2.20", Ports: []int{22}, Check: 24000}}, false},
		"port of no region": {ForwardList{{Target: "192.0.2.20", Ports: []int{30000}, Check: 24000}}, false},
		"port twice":        {ForwardList{{Target: "192.0.2.20", Ports: []int{24018}, Check: 24000}, {Target: "192.0.2.21", Ports: []int{24018}, Check: 24000}}, false},
		"check":             {ForwardList{{Target: "192.0.2.20", Ports: []int{24018}, Check: 443}}, false},
	} {
		if err := test.list.Validate(); (err == nil) != test.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	list, err := DecodeForwards([]byte(`{"jsonrpc":"2.0","method":"forwards","params":[{"target":"192.0.2.20","ports":[24018],"check":24000}]}`))
	if err != nil || len(list) != 1 || list[0].Target != "192.0.2.20" || list[0].Ports[0] != 24018 || list[0].Check != 24000 {
		t.Fatal(list, err)
	}
	for _, data := range []string{`{"jsonrpc":"2.0","method":"report","params":[]}`, `{"method":"forwards","params":[]}`, `{"jsonrpc":"2.0","method":"forwards","params":[{"listen":"0.0.0.0"}]}`, `[]`} {
		if _, err := DecodeForwards([]byte(data)); err == nil {
			t.Error("accepted", data)
		}
	}
}

func TestForwardReport(t *testing.T) {
	good := Forward{Port: 22018, Target: "192.0.2.20", Error: "listen tcp :22018: bind: address already in use"}
	for name, test := range map[string]struct {
		forwards []Forward
		ok       bool
	}{
		"none":         {nil, true},
		"ascending":    {[]Forward{{Port: 1, Target: "a"}, good}, true},
		"twice":        {[]Forward{good, good}, false},
		"port":         {[]Forward{{Port: 65536, Target: "a"}}, false},
		"target":       {[]Forward{{Port: 1, Target: "a b"}}, false},
		"control text": {[]Forward{{Port: 1, Target: "a", Error: "\x00"}}, false},
		"too many":     {make([]Forward, MaxForwards+1), false},
	} {
		if err := (FRPStatus{Forwards: test.forwards}).Validate(); (err == nil) != test.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	for check, ok := range map[LineCheck]bool{
		{Target: "192.0.2.20", Port: 9737}:                                    true,
		{Target: "ix.example.invalid", Port: 9737, SinceMS: 5, LatencyMS: 40}: true,
		{Target: "192.0.2.20", Port: 9737, SinceMS: 5, Error: "refused"}:      true,
		{Target: "", Port: 9737}:                                              false,
		{Target: "192.0.2.20"}:                                                false,
		{Target: "192.0.2.20", Port: 9737, LatencyMS: -1}:                     false,
		{Target: "192.0.2.20", Port: 9737, Error: "\x00"}:                     false,
	} {
		if err := (FRPStatus{Checks: []LineCheck{check}}).Validate(); (err == nil) != ok {
			t.Errorf("%+v: %v", check, err)
		}
	}
}
