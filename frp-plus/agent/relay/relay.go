// Package relay runs this program without an frpc: a machine that only passes
// ports on for a line signs in to no frps, has no tunnels and no frpc.toml. It
// reports to the monitor as every node does.
package relay

import (
	"context"
	"fmt"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/fatedier/frp/extension/frpmonitor/agent/forward"
	"github.com/fatedier/frp/extension/frpmonitor/agent/service"
	"github.com/fatedier/frp/extension/frpmonitor/agent/tunnels"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/extension/frpmonitor/shared/plusconfig"
	"github.com/fatedier/frp/pkg/util/log"
)

// Command is `frp-plus-agent relay --plus-config FILE`.
func Command() *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:          "relay",
		Short:        "Forward ports as a hop of a line, without an frpc",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := plusconfig.LoadAgent(path)
			if err != nil {
				return err
			}
			if cfg.Forwarding == nil {
				return fmt.Errorf("%s: a relay needs [forwarding]", path)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			// The service manager keeps the log; escape codes would only clutter it.
			log.InitLogger("console", "info", 0, true)
			log.Infof("frp-plus-agent %s runs as a relay with config file: %s", shared.Version, path)
			run(ctx, cfg)
			return nil
		},
	}
	plusconfig.Flag(cmd, &path)
	return cmd
}

// run forwards until ctx ends. The lines do not depend on the monitor.
func run(ctx context.Context, cfg shared.AgentConfig) {
	forward.Start(ctx, cfg.Forwarding)
	telemetry, err := service.Start(ctx, cfg, func() (any, []tunnels.Proxy) { return nil, nil })
	if err != nil {
		log.Warnf("frp-plus telemetry initialization failed: %v", err)
	}
	<-ctx.Done()
	telemetry.Close()
}
