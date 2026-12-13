// Command poller-maxtime runs a TSIGMA poller for MaxTime controllers on the
// TSIGMA SDK: it connects to the host, receives its assigned controllers and
// collects them with the MaxTime Source. It has no NATS setting; the host
// names the sink in every assignment.
//
// Its settings are the SDK's: -host, -token, -method-id, -workers and
// -config, or TSIGMA_HOST, TSIGMA_TOKEN, TSIGMA_METHOD_ID, TSIGMA_WORKERS and
// TSIGMA_CONFIG.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata"

	"github.com/OpenPhase-Labs-Org/tsigma-sdk/poller"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/settings"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/maxtime"
)

func main() {
	os.Exit(run())
}

// run holds the work of main so deferred cleanup runs before the process
// exits; it returns the exit code.
func run() int {
	s, err := settings.Load(os.Args[1:], os.LookupEnv)
	if err != nil {
		slog.Error("poller-maxtime: load settings", "err", err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pub := poller.NewPublisher(poller.PublisherOptions{
		Source:     maxtime.Source{},
		Provenance: maxtime.Provenance,
	})
	defer func() {
		if err := pub.Close(); err != nil {
			slog.Error("poller-maxtime: close publisher", "err", err)
		}
	}()

	slog.Info("poller-maxtime: starting", "settings", s)
	if err := poller.Serve(ctx, s, pub, poller.Info{Description: "Q-Free MaxTime poller"}); err != nil {
		slog.Error("poller-maxtime: serve failed", "err", err)
		return 1
	}
	return 0
}
