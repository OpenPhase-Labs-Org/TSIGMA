// Command tsigma runs the TSIGMA core: in-memory stores, the
// per-controller-type assignment pools and the coordination server.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata"

	coreapp "github.com/OpenPhase-Labs-Org/tsigma/internal/core/app"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/stream"
)

func main() {
	listen := flag.String("listen", "", "coordination listen address (host:port)")
	instanceTokens := pairFlag{}
	flag.Var(instanceTokens, "poller-token", "poller credential as <instance>=<token>; repeatable")
	pollerMethods := pairFlag{}
	flag.Var(pollerMethods, "poller-method", "poller method as <instance>=<method id>; repeatable")
	typeMethods := pairFlag{}
	flag.Var(typeMethods, "type-method", "controller type method as <controller type id>=<method id>; repeatable")
	defaultTZ := flag.String("default-timezone", "", "installation IANA zone; empty means the host system's zone")
	natsURL := flag.String("nats", "", "NATS server URL; empty means no event stream")
	streamName := flag.String("stream-name", stream.DefaultName, "JetStream event stream name")
	streamReplicas := flag.Int("stream-replicas", stream.DefaultReplicas, "JetStream event stream replicas")
	streamMaxAge := flag.Duration("stream-max-age", stream.DefaultMaxAge, "JetStream event stream max message age")
	flag.Parse()

	if *listen == "" {
		slog.Error("tsigma: -listen is required")
		os.Exit(2)
	}
	tokens := make(map[string]string, len(instanceTokens))
	for instance, token := range instanceTokens {
		tokens[token] = instance
	}
	cfg, err := buildConfig(tokens, pollerMethods, typeMethods)
	if err != nil {
		slog.Error("tsigma: every poller needs a -poller-method", "err", err)
		os.Exit(2)
	}

	tz := *defaultTZ
	if tz == "" {
		if tz, err = coreapp.SystemTimezone(); err != nil {
			slog.Error("tsigma: no installation timezone; set -default-timezone or TZ", "err", err)
			os.Exit(1)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		slog.Error("tsigma: listen failed", "addr", *listen, "err", err)
		stop()
		os.Exit(1)
	}
	slog.Info("tsigma: serving coordination", "addr", lis.Addr().String(), "pollers", len(tokens), "timezone", tz)
	cfg.DefaultTimezone = tz
	cfg.NATSURL = *natsURL
	cfg.Stream = stream.Config{
		Name:     *streamName,
		Replicas: *streamReplicas,
		MaxAge:   *streamMaxAge,
	}
	a, err := coreapp.New(cfg)
	if err != nil {
		slog.Error("tsigma: build core failed", "err", err)
		stop()
		os.Exit(1)
	}
	if err := a.Serve(ctx, lis); err != nil {
		slog.Error("tsigma: serve failed", "err", err)
		stop()
		os.Exit(1)
	}
}
