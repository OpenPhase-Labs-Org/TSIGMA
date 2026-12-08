// Package stream ensures the core's JetStream event stream exists.
//
// The core creates the stream at startup (ADR-0006): one stream carrying
// every event subject (bus.EventWildcard) and every decode-failure subject
// (bus.FailWildcard), file storage, with name, replicas and max age taken
// from Config.
package stream

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/bus"
)

// Defaults for a zero Config field.
const (
	// DefaultName is the stream name.
	DefaultName = "TSIGMA_EVENTS"
	// DefaultReplicas is the number of stream replicas.
	DefaultReplicas = 1
	// DefaultMaxAge is how long a message is kept.
	DefaultMaxAge = 24 * time.Hour
)

// ErrEnsure is wrapped by every error from stream setup.
var ErrEnsure = errors.New("stream: ensure failed")

// Config holds the stream settings. A zero field means its default.
type Config struct {
	Name     string
	Replicas int
	MaxAge   time.Duration
}

// withDefaults returns cfg with every zero field set to its default.
func (cfg Config) withDefaults() Config {
	if cfg.Name == "" {
		cfg.Name = DefaultName
	}
	if cfg.Replicas == 0 {
		cfg.Replicas = DefaultReplicas
	}
	if cfg.MaxAge == 0 {
		cfg.MaxAge = DefaultMaxAge
	}
	return cfg
}

// Ensure creates the event stream described by cfg, or updates it in place
// if it already exists. Any failure returns an error wrapping ErrEnsure.
func Ensure(ctx context.Context, js jetstream.JetStream, cfg Config) error {
	if js == nil {
		return fmt.Errorf("%w: nil JetStream", ErrEnsure)
	}
	cfg = cfg.withDefaults()
	_, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:     cfg.Name,
		Subjects: []string{bus.EventWildcard, bus.FailWildcard},
		Storage:  jetstream.FileStorage,
		Replicas: cfg.Replicas,
		MaxAge:   cfg.MaxAge,
	})
	if err != nil {
		return fmt.Errorf("%w: stream %q: %v", ErrEnsure, cfg.Name, err)
	}
	return nil
}
