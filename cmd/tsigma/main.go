// Command tsigma runs the TSIGMA core: in-memory stores, the
// per-controller-type assignment pools and the coordination server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	_ "time/tzdata"

	coreapp "github.com/OpenPhase-Labs-Org/tsigma/internal/core/app"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/coord"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/stream"
)

// errBadPollerToken is returned for a -poller-token value not of the form
// <id>=<token>.
var errBadPollerToken = errors.New("want <id>=<token>")

// pollerTokens collects repeated -poller-token <id>=<token> flags into a
// token -> poller id map.
type pollerTokens map[string]string

func (p pollerTokens) String() string {
	return fmt.Sprintf("%d poller token(s)", len(p))
}

func (p pollerTokens) Set(v string) error {
	id, token, ok := strings.Cut(v, "=")
	if !ok || id == "" || token == "" {
		return errBadPollerToken
	}
	p[token] = id
	return nil
}

// errBadPollerType is returned for a -poller-type value not of the form
// <poller id>=<controller type id>.
var errBadPollerType = errors.New("want <poller id>=<controller type id>")

// pollerTypes collects repeated -poller-type <poller id>=<controller type id>
// flags into a poller id -> controller type id map.
type pollerTypes map[string]string

func (p pollerTypes) String() string {
	return fmt.Sprintf("%d poller type(s)", len(p))
}

func (p pollerTypes) Set(v string) error {
	id, typeID, ok := strings.Cut(v, "=")
	if !ok || id == "" || typeID == "" {
		return errBadPollerType
	}
	p[id] = typeID
	return nil
}

func main() {
	listen := flag.String("listen", "", "coordination listen address (host:port)")
	tokens := pollerTokens{}
	flag.Var(tokens, "poller-token", "poller credential as <id>=<token>; repeatable")
	types := pollerTypes{}
	flag.Var(types, "poller-type", "poller controller type as <poller id>=<controller type id>; repeatable")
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
	if err := coord.CheckPollerMethods(tokens, types); err != nil {
		slog.Error("tsigma: every poller needs a -poller-type", "err", err)
		os.Exit(2)
	}

	tz := *defaultTZ
	if tz == "" {
		var err error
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
	cfg := coreapp.Config{
		Tokens:          tokens,
		PollerMethods:   types,
		DefaultTimezone: tz,
		NATSURL:         *natsURL,
		Stream: stream.Config{
			Name:     *streamName,
			Replicas: *streamReplicas,
			MaxAge:   *streamMaxAge,
		},
	}
	if err := coreapp.New(cfg).Serve(ctx, lis); err != nil {
		slog.Error("tsigma: serve failed", "err", err)
		stop()
		os.Exit(1)
	}
}
