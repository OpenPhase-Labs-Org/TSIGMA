// Command poller-maxtime runs a TSIGMA poller for MaxTime controllers: it
// connects to the core, receives its assigned signals and collects them with
// the MaxTime Collector. It has no NATS setting; the core names the sink in
// every assignment.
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
	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/maxtime"
)

func main() {
	os.Exit(run())
}

// run holds the work of main so deferred cleanup runs before the process
// exits; it returns the exit code.
func run() int {
	core := flag.String("core", "", "core coordination address (host:port)")
	token := flag.String("token", "", "poller bearer token")
	workers := flag.Int("workers", client.DefaultWorkers, "most collects in flight at once")
	flag.Parse()

	if *core == "" || *token == "" {
		slog.Error("poller-maxtime: -core and -token are required")
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	col := maxtime.NewCollector(maxtime.CollectorOptions{})
	defer func() {
		if err := col.Close(); err != nil {
			slog.Error("poller-maxtime: close collector", "err", err)
		}
	}()

	slog.Info("poller-maxtime: starting", "core", *core, "workers", *workers)
	err := pollerapp.Run(ctx, pollerapp.Config{
		Core:      *core,
		Token:     *token,
		Workers:   *workers,
		Collector: col,
	})
	if err != nil {
		slog.Error("poller-maxtime: run failed", "err", err)
		return 1
	}
	return 0
}
