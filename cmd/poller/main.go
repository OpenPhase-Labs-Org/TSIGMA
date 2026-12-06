// Command poller runs a TSIGMA poller: it connects to the core, receives
// its assigned signals and collects them with the stub Collector.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata"

	pollerapp "github.com/OpenPhase-Labs-Org/tsigma/internal/poller/app"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/client"
)

func main() {
	core := flag.String("core", "", "core coordination address (host:port)")
	token := flag.String("token", "", "poller bearer token")
	workers := flag.Int("workers", client.DefaultWorkers, "most collects in flight at once")
	flag.Parse()

	if *core == "" || *token == "" {
		slog.Error("poller: -core and -token are required")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	slog.Info("poller: starting", "core", *core, "workers", *workers)
	err := pollerapp.Run(ctx, pollerapp.Config{
		Core:      *core,
		Token:     *token,
		Workers:   *workers,
		Collector: pollerapp.StubCollector{},
	})
	if err != nil {
		slog.Error("poller: run failed", "err", err)
		stop()
		os.Exit(1)
	}
}
