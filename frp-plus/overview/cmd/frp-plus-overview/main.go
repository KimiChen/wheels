// Command frp-plus-overview serves one read-only status page for several
// regional frp-plus-server monitors.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/fatedier/frp/extension/frpmonitor/overview"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// run keeps the native tools' shape: `verify -c FILE` checks a configuration,
// `-c FILE` serves it. Results go to stdout as JSON, diagnostics to stderr.
func run(args []string) int {
	verify := len(args) > 0 && args[0] == "verify"
	if verify {
		args = args[1:]
	}
	flags := flag.NewFlagSet("frp-plus-overview", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	path := flags.String("c", "", "configuration file (JSON)")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: frp-plus-overview [verify] -c overview.json")
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *path == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	cfg, err := overview.LoadConfig(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "frp-plus-overview:", err)
		return 1
	}
	if verify {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "regions": len(cfg.Regions)})
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	service, err := overview.Start(ctx, cfg, log.New(os.Stderr, "", log.LstdFlags|log.LUTC))
	if err != nil {
		fmt.Fprintln(os.Stderr, "frp-plus-overview:", err)
		return 1
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"listening": service.Address(), "regions": len(cfg.Regions)})
	// A signal ends ctx and with it the service; a failed listener ends only
	// the service, and must not leave the process idling without one.
	<-service.Done()
	service.Close()
	if err := service.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "frp-plus-overview:", err)
		return 1
	}
	return 0
}
