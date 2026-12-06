// Package app composes the core coordination service: the in-memory signal
// and checkpoint stores, the assignment engine, the high-water mark policy
// and the gRPC coordination server.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	coordv1 "github.com/OpenPhase-Labs-Org/tsigma/gen/tsigma/coord/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/assign"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/coord"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/marks"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
	"google.golang.org/grpc"
)

// ErrAlreadyServing is returned by Serve while another Serve call on the
// same App has not yet returned.
var ErrAlreadyServing = errors.New("app: already serving")

// Config configures a core App. Zero values take the defaults of the
// packages they are passed to.
type Config struct {
	// Tokens maps a poller bearer token to its poller id.
	Tokens map[string]string
	// DefaultTimezone is the installation's IANA zone, applied to signals
	// whose collection block sets no source_timezone; empty means the host
	// system's zone (SystemTimezone). If that is not found the zone stays
	// empty and such signals are unpollable - there is no UTC fallback.
	DefaultTimezone string
	// GracePeriod is how long a disconnected poller keeps its signals
	// before they are reassigned; zero means assign.DefaultGracePeriod.
	GracePeriod time.Duration
}

// App is the composed core service. Its stores live as long as the App, so
// they survive Serve returning and being called again.
type App struct {
	store  *signals.Store
	server *coord.Server

	serving sync.Mutex
}

// New builds an App from cfg.
func New(cfg Config) *App {
	if cfg.DefaultTimezone == "" {
		tz, err := SystemTimezone()
		if err != nil {
			slog.Warn("app: no default timezone; signals without source_timezone are unpollable", "err", err)
		}
		cfg.DefaultTimezone = tz
	}
	checkpoints := signals.NewCheckpointStore()
	store := signals.NewStore(signals.StoreOptions{
		DefaultTimezone: cfg.DefaultTimezone,
		Checkpoints:     checkpoints,
	})
	engine := assign.NewEngine(assign.Options{GracePeriod: cfg.GracePeriod})
	policy := marks.NewPolicy(marks.Options{
		Checkpoints: checkpoints,
		Owners:      coord.EngineOwners{Engine: engine},
		Signals:     coord.StoreSignals{Store: store},
	})
	server := coord.NewServer(coord.Options{
		Signals:    store,
		Engine:     engine,
		Marks:      policy,
		Identities: coord.NewTokenIdentities(cfg.Tokens),
	})
	return &App{store: store, server: server}
}

// Store returns the App's signal store.
func (a *App) Store() *signals.Store {
	return a.store
}

// Serve serves the coordination service on lis until ctx ends, then stops
// the gRPC server (which closes lis and ends every open stream) and returns
// nil. It returns an error if serving fails before ctx ends. Only one Serve
// may run at a time; a concurrent call returns ErrAlreadyServing.
func (a *App) Serve(ctx context.Context, lis net.Listener) error {
	if !a.serving.TryLock() {
		return ErrAlreadyServing
	}
	defer a.serving.Unlock()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	started := make(chan struct{})
	go func() {
		defer close(started)
		a.server.Start(runCtx)
	}()
	defer func() { <-started }()

	gs := grpc.NewServer()
	coordv1.RegisterCoordinationServiceServer(gs, a.server)
	served := make(chan error, 1)
	go func() { served <- gs.Serve(lis) }()

	var err error
	select {
	case <-ctx.Done():
		gs.Stop()
		err = <-served
	case err = <-served:
		gs.Stop()
	}
	if err != nil {
		return fmt.Errorf("app: serve: %w", err)
	}
	return nil
}
