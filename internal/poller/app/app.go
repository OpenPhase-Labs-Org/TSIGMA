// Package app composes the poller process: it dials the core and runs a
// poller client with the given Collector.
package app

import (
	"context"
	"fmt"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/client"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Config configures a poller run.
type Config struct {
	// Core is the core's coordination address (host:port).
	Core string
	// Token is the poller's bearer token.
	Token string
	// Workers is the most collects in flight at once; zero means
	// client.DefaultWorkers.
	Workers int
	// Collector collects one assigned signal; required.
	Collector client.Collector
}

// Run connects to the core and collects the assigned signals until ctx
// ends. It returns client.ErrNoCollector when cfg has no Collector.
func Run(ctx context.Context, cfg Config) error {
	c := client.New(client.Options{
		Dial: func(context.Context) (grpc.ClientConnInterface, error) {
			conn, err := grpc.NewClient(cfg.Core, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				return nil, fmt.Errorf("app: dial core %s: %w", cfg.Core, err)
			}
			return conn, nil
		},
		Token:     cfg.Token,
		Collector: cfg.Collector,
		Workers:   cfg.Workers,
	})
	return c.Run(ctx)
}
