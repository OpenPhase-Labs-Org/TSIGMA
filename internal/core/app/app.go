// Package app composes the core coordination service: the in-memory signal
// and checkpoint stores, the per-controller-type assignment pools, the
// high-water mark policy
// and the gRPC coordination server.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"sync"
	"time"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/assign"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/coord"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/marks"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/stream"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/grpc"
)

// ErrAlreadyServing is returned by Serve while another Serve call on the
// same App has not yet returned.
var ErrAlreadyServing = errors.New("app: already serving")

// ErrEmptyTypeMethod is returned by New when Config.TypeMethods maps a
// controller type to an empty method id.
var ErrEmptyTypeMethod = errors.New("app: empty method id for controller type")

// Config configures a core App. Zero values take the defaults of the
// packages they are passed to.
type Config struct {
	// Tokens maps a poller bearer token to its poller id.
	Tokens map[string]string
	// PollerMethods maps a poller instance id to its method id; an instance
	// without a method id is refused at Connect (see coord.CheckPollerMethods).
	PollerMethods map[string]string
	// DefaultTimezone is the installation's IANA zone, applied to signals
	// whose collection block sets no source_timezone; empty means the host
	// system's zone (SystemTimezone). If that is not found the zone stays
	// empty and such signals are unpollable - there is no UTC fallback.
	DefaultTimezone string
	// GracePeriod is how long a disconnected poller keeps its signals
	// before they are reassigned; zero means assign.DefaultGracePeriod.
	GracePeriod time.Duration
	// NATSURL is the NATS server URL. When set, Serve connects to it and
	// ensures the event stream exists before serving; empty means no NATS.
	NATSURL string
	// Stream configures the event stream; zero fields take the stream
	// package defaults.
	Stream stream.Config
	// TypeMethods maps a controller type id to the method id whose pollers
	// collect that type's signals; a type without an entry keeps the method
	// id it already has (empty for the built-in types), and its signals are
	// unpollable until one is set.
	TypeMethods map[string]string
}

// natsConnectTimeout bounds the initial NATS connection attempt in Serve.
const natsConnectTimeout = 5 * time.Second

// App is the composed core service. Its stores live as long as the App, so
// they survive Serve returning and being called again.
type App struct {
	store  *signals.Store
	server *coord.Server

	natsURL   string
	streamCfg stream.Config

	serving sync.Mutex
}

// New builds an App from cfg. It sets each Config.TypeMethods entry as that
// controller type's method id; an entry naming an unknown type returns an
// error wrapping signals.ErrUnknownControllerType, and an empty method id
// returns an error wrapping ErrEmptyTypeMethod. On error the App is nil.
func New(cfg Config) (*App, error) {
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
	if err := setTypeMethods(store, cfg.TypeMethods); err != nil {
		return nil, err
	}
	pools := assign.NewPools(assign.Options{GracePeriod: cfg.GracePeriod})
	policy := marks.NewPolicy(marks.Options{
		Checkpoints: checkpoints,
		Owners:      coord.EngineOwners{Engine: pools},
		Signals:     coord.StoreSignals{Store: store},
	})
	server := coord.NewServer(coord.Options{
		Signals:       store,
		Engine:        pools,
		Marks:         policy,
		Identities:    coord.NewTokenIdentities(cfg.Tokens),
		PollerMethods: cfg.PollerMethods,
		Sink:          natsSink(cfg.NATSURL),
	})
	return &App{store: store, server: server, natsURL: cfg.NATSURL, streamCfg: cfg.Stream}, nil
}

// setTypeMethods sets the method id of each controller type in methods, in
// sorted type id order so the error for a bad config is deterministic.
func setTypeMethods(store *signals.Store, methods map[string]string) error {
	typeIDs := make([]string, 0, len(methods))
	for typeID := range methods {
		typeIDs = append(typeIDs, typeID)
	}
	sort.Strings(typeIDs)
	for _, typeID := range typeIDs {
		m := methods[typeID]
		if m == "" {
			return fmt.Errorf("controller type %s: %w", typeID, ErrEmptyTypeMethod)
		}
		ct, err := store.ControllerType(typeID)
		if err != nil {
			return err
		}
		ct.MethodID = m
		if err := store.UpsertControllerType(ct); err != nil {
			return err
		}
	}
	return nil
}

// natsSink returns the JetStream sink pollers are sent (decision 13): its
// connection lists the core's own NATS URL under bus.SinkKeyURLs. An
// empty url means no sink, so it returns nil.
func natsSink(url string) *methodv1.Sink {
	if url == "" {
		return nil
	}
	return bus.NewJetStreamSink(url)
}

// Store returns the App's signal store.
func (a *App) Store() *signals.Store {
	return a.store
}

// Serve serves the coordination service on lis until ctx ends, then stops
// the gRPC server (which closes lis and ends every open stream) and returns
// nil. It returns an error if serving fails before ctx ends. Only one Serve
// may run at a time; a concurrent call returns ErrAlreadyServing.
//
// When the Config named a NATS URL, Serve first connects and ensures the
// event stream exists; if that fails it closes lis and returns an error
// wrapping stream.ErrEnsure without serving. The connection is closed when
// Serve returns.
func (a *App) Serve(ctx context.Context, lis net.Listener) error {
	if !a.serving.TryLock() {
		return ErrAlreadyServing
	}
	defer a.serving.Unlock()

	if a.natsURL != "" {
		nc, err := a.connectStream(ctx)
		if err != nil {
			if cerr := lis.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
				slog.Warn("app: close listener after stream setup failure", "err", cerr)
			}
			return err
		}
		defer nc.Close()
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	started := make(chan struct{})
	go func() {
		defer close(started)
		a.server.Start(runCtx)
	}()
	defer func() { <-started }()

	gs := grpc.NewServer()
	methodv1.RegisterMethodServiceServer(gs, a.server)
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

// connectStream connects to the configured NATS URL and ensures the event
// stream exists. Every failure wraps stream.ErrEnsure; on failure the
// connection is closed.
func (a *App) connectStream(ctx context.Context) (*nats.Conn, error) {
	nc, err := nats.Connect(a.natsURL, nats.Timeout(natsConnectTimeout))
	if err != nil {
		return nil, fmt.Errorf("%w: connect: %v", stream.ErrEnsure, err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("%w: jetstream: %v", stream.ErrEnsure, err)
	}
	if err := stream.Ensure(ctx, js, a.streamCfg); err != nil {
		nc.Close()
		return nil, fmt.Errorf("app: %w", err)
	}
	return nc, nil
}
