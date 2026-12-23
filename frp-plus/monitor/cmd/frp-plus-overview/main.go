// Command frp-plus-overview manages and watches the nodes of all regions.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	// A small installation may lack the zone files; the accounting calendar
	// must not depend on them.
	_ "time/tzdata"

	"github.com/fatedier/frp/extension/frpmonitor/monitor"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/extension/frpmonitor/shared/plusconfig"
	"github.com/fatedier/frp/pkg/util/log"
)

func main() { os.Exit(run(os.Args[1:])) }

// run keeps the shape of the native tools: `verify -c FILE` checks a
// configuration, `-c FILE` serves it.
func run(args []string) int {
	verify := len(args) > 0 && args[0] == "verify"
	if verify {
		args = args[1:]
	}
	flags := flag.NewFlagSet("frp-plus-overview", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	path := flags.String("c", "", "configuration file")
	version := flags.Bool("version", false, "print the version")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: frp-plus-overview [verify] -c frp-plus-overview.toml")
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *version {
		fmt.Printf("frp-plus-overview %s\n", shared.Version)
		return 0
	}
	if *path == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	cfg, err := plusconfig.LoadMonitor(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "frp-plus-overview:", err)
		return 1
	}
	if verify {
		fmt.Printf("frp-plus-overview: the configuration file %s syntax is ok, %d regions\n", *path, len(cfg.Regions))
		return 0
	}

	// systemd keeps the log; escape codes would only clutter it.
	log.InitLogger("console", "info", 0, true)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	service, err := monitor.Start(ctx, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "frp-plus-overview:", err)
		return 1
	}
	log.Infof("frp-plus-overview %s listens on %s and manages %d regions", shared.Version, service.Address(), len(cfg.Regions))
	// A signal ends ctx and with it the service; a failed listener ends only
	// the service, and must not leave the process idling without one.
	<-service.Done()
	service.Close()
	if err := service.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "frp-plus-overview: the listener stopped:", err)
		return 1
	}
	return 0
}
