package plusconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/pkg/config"
)

const agentToken = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

const regionTOML = `[[regions]]
id = "hk"
name = "香港"
number = 1
serverAddr = "hk.example.invalid"
serverPort = 9737
token = "secret"
`

const regionYAML = `regions:
- id: hk
  name: 香港
  number: 1
  serverAddr: hk.example.invalid
  serverPort: 9737
  token: secret
`

func write(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMonitorConfigurationFormats(t *testing.T) {
	for name, content := range map[string]string{
		"frp-plus-overview.toml": `databaseFile = "control.sqlite"
historyDataPath = "history"
githubClientID = "fixture-client"
githubClientSecret = "fixture-secret"
githubCallbackURL = "https://monitor.example.invalid/api/admin/v1/auth/github/callback"
githubAdminIDs = [42]
` + regionTOML + `
[[lines]]
name = "line"
region = "hk"
[[lines.hops]]
node = 8
addr = "192.0.2.10"
`,
		"frp-plus-overview.yaml": `databaseFile: control.sqlite
historyDataPath: history
githubClientID: fixture-client
githubClientSecret: fixture-secret
githubCallbackURL: https://monitor.example.invalid/api/admin/v1/auth/github/callback
githubAdminIDs: [42]
lines: [{name: line, region: hk, hops: [{node: 8, addr: 192.0.2.10}]}]
` + regionYAML,
		"frp-plus-overview.json": `{"databaseFile":"control.sqlite","historyDataPath":"history","githubClientID":"fixture-client","githubClientSecret":"fixture-secret","githubCallbackURL":"https://monitor.example.invalid/api/admin/v1/auth/github/callback","githubAdminIDs":[42],"lines":[{"name":"line","region":"hk","hops":[{"node":8,"addr":"192.0.2.10"}]}],"regions":[{"id":"hk","name":"香港","number":1,"serverAddr":"hk.example.invalid","serverPort":9737,"token":"secret"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, err := LoadMonitor(write(t, name, content))
			if err != nil {
				t.Fatal(err)
			}
			if c.DatabaseFile != "control.sqlite" || c.HistoryDataPath != "history" || c.GitHubClientSecret != "fixture-secret" ||
				len(c.GitHubAdminIDs) != 1 || c.GitHubAdminIDs[0] != 42 || c.RetentionDays != 7 || c.BindAddr != "127.0.0.1" || len(c.Regions) != 1 || c.Regions[0].Token != "secret" || c.Regions[0].Name != "香港" || len(c.Lines) != 1 || c.Lines[0].Hops[0] != (shared.HopConfig{Node: 8, Addr: "192.0.2.10"}) {
				t.Fatal("loader lost monitoring fields or defaults")
			}
		})
	}
}

func TestAgentConfiguration(t *testing.T) {
	c, err := LoadAgent(write(t, "frp-plus-agent.toml", `endpoint = "wss://monitor.example.invalid/agent/v1/ws"
token = "`+agentToken+`"
iface = "eth0"
[publicIP]
enabled = false
[[forwards]]
target = "192.0.2.20"
ports = [22018, 22078]
check = 9737
[[forwards]]
listen = "127.0.0.1"
target = "192.0.2.20"
ports = [9737]
`))
	if err != nil || !c.Enabled || c.Token != agentToken || c.Iface != "eth0" || c.PublicIP == nil || len(c.Forwards) != 2 || c.Forwards[0].Ports[1] != 22078 || c.Forwards[0].Check != 9737 || c.Forwards[1].Listen != "127.0.0.1" {
		t.Fatal("loader lost telemetry fields:", err)
	}
}

func TestEnvironmentTemplate(t *testing.T) {
	path := write(t, "frp-plus-overview.yaml", `databaseFile: control.sqlite
historyDataPath: {{ printf "%q" (or .Envs.FRP_MONITOR_HISTORY_DATA_PATH "") }}
`+regionYAML)
	// The native loader reads the environment once per process, so this checks
	// the unset value; what matters is that the template is rendered at all.
	c, err := LoadMonitor(path)
	if err != nil || c.HistoryDataPath != "" {
		t.Fatal("template not rendered:", err)
	}
}

// Each file refuses what belongs into the other one: the setting would have no
// effect there, and a native file with frp-plus fields is one the original
// programs reject.
func TestMisplacedSettingsAreRefused(t *testing.T) {
	for _, content := range []string{
		"databaseFile = \"control.sqlite\"\nbindPort = 7401\nauth.token = \"x\"\n",
		"databaseFile = \"control.sqlite\"\nenabled = true\n",
		"databaseFile = \"control.sqlite\"\nserverID = \"x\"\n",
		"databaseFile = \"control.sqlite\"\nhistoryEnabled = true\n",
		"[monitor]\ndatabaseFile = \"control.sqlite\"\n",
	} {
		if _, err := LoadMonitor(write(t, "frp-plus-overview.toml", content+regionTOML)); err == nil {
			t.Errorf("accepted %q", content)
		}
	}
	valid := "endpoint = \"wss://monitor.example.invalid/agent/v1/ws\"\ntoken = \"" + agentToken + "\"\n"
	for _, extra := range []string{"serverAddr = \"192.0.2.1\"\n", "[[proxies]]\nname = \"web\"\n", "tokenFile = \"agent.token\"\n"} {
		if _, err := LoadAgent(write(t, "frp-plus-agent.toml", valid+extra)); err == nil {
			t.Errorf("accepted %q", extra)
		}
	}
	if _, _, err := config.LoadServerConfig(write(t, "frps.toml", "bindPort = 7000\n[monitor]\ndatabaseFile = \"control.sqlite\"\n"), true); err == nil {
		t.Error("frps.toml accepted a monitor section")
	}
	if _, err := config.LoadClientConfigResult(write(t, "frpc.toml", "serverPort = 7000\n[telemetry]\niface = \"eth0\"\n"), true); err == nil {
		t.Error("frpc.toml accepted a telemetry section")
	}
}

func TestFileProtectionAndErrors(t *testing.T) {
	content := "databaseFile = \"control.sqlite\"\n" + regionTOML
	for mode, valid := range map[os.FileMode]bool{0o600: true, 0o640: true, 0o440: true, 0o644: false, 0o660: false, 0o604: false, 0o700: false} {
		path := write(t, "frp-plus-overview.toml", content)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadMonitor(path); (err == nil) != valid {
			t.Errorf("mode %o: %v", mode, err)
		}
	}
	if _, err := LoadMonitor(filepath.Join(t.TempDir(), "frp-plus-overview.toml")); err == nil {
		t.Error("accepted a missing file")
	}
	// Errors reach the system log, so they name the file and never a credential.
	const secret = "fixture secret with spaces"
	for _, bad := range []string{
		"githubClientSecret = \"" + secret + "\"\n", "githubClientSecret = [\"" + secret + "\"]\n", "githubClientSecret = \"" + secret + "\n",
	} {
		path := write(t, "frp-plus-overview.toml", content+bad)
		_, err := LoadMonitor(path)
		if err == nil || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), secret) {
			t.Errorf("unhelpful or revealing error: %v", err)
		}
	}
}
