// Package plusconfig loads frp-plus.toml and frp-plus-agent.toml. They hold
// everything frp-plus adds to FRP, so frps.toml and frpc.toml next to them stay
// files that the original programs accept as well.
package plusconfig

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/pkg/config"
)

// Flag adds --plus-config to one command. It is not a persistent flag: only
// running and verifying read the file, the other frpc commands would ignore it.
func Flag(cmd *cobra.Command, path *string) {
	cmd.Flags().StringVar(path, "plus-config", "", "config file of frp-plus; without it only the original FRP functions run")
}

// LoadMonitor reads the configuration of the monitor in frps.
func LoadMonitor(path string) (shared.MonitorConfig, error) {
	c := shared.MonitorConfig{Enabled: true}
	err := load(path, &c)
	return c, err
}

// LoadAgent reads the configuration of the telemetry in frpc.
func LoadAgent(path string) (shared.AgentConfig, error) {
	c := shared.AgentConfig{Enabled: true}
	err := load(path, &c)
	return c, err
}

// load accepts what FRP accepts for its own files: TOML, YAML or JSON with the
// same environment templates. Unknown fields are always refused, whatever
// --strict_config says, because a native field in this file has no effect.
func load(path string, c interface{ Complete() error }) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	// The file holds credentials. Its group may read it, so that root can own
	// the file while the service only reads it.
	if info.Mode().Perm()&^0o640 != 0 {
		return fmt.Errorf("%s holds credentials and must have mode 0600 or 0640", path)
	}
	if err := config.LoadConfigureFromFile(path, c, true); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := c.Complete(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
