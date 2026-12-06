// Command tsigma runs the TSIGMA core: in-memory stores, the assignment
// engine and the coordination server.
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

func main() {
	listen := flag.String("listen", "", "coordination listen address (host:port)")
	tokens := pollerTokens{}
	flag.Var(tokens, "poller-token", "poller credential as <id>=<token>; repeatable")
	defaultTZ := flag.String("default-timezone", "", "installation IANA zone; empty means the host system's zone")
	flag.Parse()

	if *listen == "" {
		slog.Error("tsigma: -listen is required")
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
	if err := coreapp.New(coreapp.Config{Tokens: tokens, DefaultTimezone: tz}).Serve(ctx, lis); err != nil {
		slog.Error("tsigma: serve failed", "err", err)
		stop()
		os.Exit(1)
	}
}
