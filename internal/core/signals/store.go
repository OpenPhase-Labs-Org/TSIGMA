// Package signals holds the core's signal configuration and polling marks.
package signals

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"sync"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock"
)

// ErrNotFound is returned when a signal does not exist.
var ErrNotFound = errors.New("signals: not found")

// ErrInvalidSignal is returned when a signal is missing a required field.
var ErrInvalidSignal = errors.New("signals: invalid signal")

// DefaultPollInterval is Python's collector_poll_interval.
const DefaultPollInterval = 300 * time.Second

// DefaultPollTimeout is the installation poll timeout used when
// StoreOptions.DefaultPollTimeout is not positive.
const DefaultPollTimeout = 10 * time.Second

// defaultSubscriberBuffer is used when StoreOptions.SubscriberBuffer is not positive.
const defaultSubscriberBuffer = 64

// Signal is one traffic signal, with the Python baseline's columns.
// Optional UUID foreign keys are empty when absent; a zero IPAddress is absent.
type Signal struct {
	SignalID         string
	PrimaryStreet    string
	SecondaryStreet  string
	Note             string
	Latitude         *float64
	Longitude        *float64
	JurisdictionID   string
	RegionID         string
	CorridorID       string
	ControllerTypeID string
	IPAddress        netip.Addr
	Metadata         map[string]any
	Enabled          bool
	StartDate        *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// StoreOptions configures a Store.
type StoreOptions struct {
	// Clock supplies write times; nil means the system clock.
	Clock clock.Clock
	// DefaultPollInterval applies when a collection block has no
	// poll_interval_seconds; zero means DefaultPollInterval.
	DefaultPollInterval time.Duration
	// DefaultPollTimeout applies when a collection block has no
	// timeout_seconds; zero means DefaultPollTimeout.
	DefaultPollTimeout time.Duration
	// DefaultTimezone is the installation's IANA zone, applied when a
	// collection block has no source_timezone.
	DefaultTimezone string
	// SubscriberBuffer bounds each subscriber's queue; non-positive means a default.
	SubscriberBuffer int
	// Checkpoints is the checkpoint store whose marks cascade on delete;
	// nil means the store makes its own.
	Checkpoints *CheckpointStore
}

// Store holds signals in memory.
type Store struct {
	clock           clock.Clock
	pollInterval    time.Duration
	pollTimeout     time.Duration
	defaultTimezone string
	subBuffer       int
	checkpoints     *CheckpointStore

	mu              sync.RWMutex
	signals         map[string]Signal
	controllerTypes map[string]ControllerType
	subs            map[*Subscription]struct{}
}

// NewStore returns a Store with no signals and the built-in controller types.
func NewStore(opts StoreOptions) *Store {
	s := &Store{
		clock:           opts.Clock,
		pollInterval:    opts.DefaultPollInterval,
		pollTimeout:     opts.DefaultPollTimeout,
		defaultTimezone: opts.DefaultTimezone,
		subBuffer:       opts.SubscriberBuffer,
		checkpoints:     opts.Checkpoints,
		signals:         make(map[string]Signal),
		controllerTypes: make(map[string]ControllerType),
		subs:            make(map[*Subscription]struct{}),
	}
	if s.clock == nil {
		s.clock = clock.Real()
	}
	if s.pollInterval <= 0 {
		s.pollInterval = DefaultPollInterval
	}
	if s.pollTimeout <= 0 {
		s.pollTimeout = DefaultPollTimeout
	}
	if s.subBuffer <= 0 {
		s.subBuffer = defaultSubscriberBuffer
	}
	if s.checkpoints == nil {
		s.checkpoints = NewCheckpointStore()
	}
	for _, ct := range builtInControllerTypes() {
		s.controllerTypes[ct.ID] = ct
	}
	return s
}

// Upsert inserts or replaces a signal. The store sets CreatedAt on insert and
// UpdatedAt on every write from its clock; caller-supplied values are ignored.
func (s *Store) Upsert(sig Signal) error {
	if sig.SignalID == "" {
		return fmt.Errorf("%w: empty signal_id", ErrInvalidSignal)
	}
	if sig.PrimaryStreet == "" {
		return fmt.Errorf("%w: signal %s: empty primary_street", ErrInvalidSignal, sig.SignalID)
	}
	stored := sig.clone()

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	kind := ChangeAdded
	if prev, ok := s.signals[sig.SignalID]; ok {
		kind = ChangeUpdated
		stored.CreatedAt = prev.CreatedAt
	} else {
		stored.CreatedAt = now
	}
	stored.UpdatedAt = now
	s.signals[sig.SignalID] = stored
	s.publishLocked(ChangeEvent{Kind: kind, SignalID: sig.SignalID})
	return nil
}

// Get returns a signal by id, or an error wrapping ErrNotFound.
func (s *Store) Get(id string) (Signal, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sig, ok := s.signals[id]
	if !ok {
		return Signal{}, fmt.Errorf("signal %s: %w", id, ErrNotFound)
	}
	return sig.clone(), nil
}

// Delete removes a signal and its checkpoints, or returns an error wrapping ErrNotFound.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.signals[id]; !ok {
		return fmt.Errorf("signal %s: %w", id, ErrNotFound)
	}
	delete(s.signals, id)
	s.checkpoints.deleteSignal(id)
	s.publishLocked(ChangeEvent{Kind: ChangeRemoved, SignalID: id})
	return nil
}

// ListPollable splits the stored signals, ordered by signal id, into those
// that can be polled and those that cannot, each with its reason.
func (s *Store) ListPollable() ([]Pollable, []Unpollable) {
	s.mu.RLock()
	ids := make([]string, 0, len(s.signals))
	for id := range s.signals {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	sigs := make([]Signal, 0, len(ids))
	for _, id := range ids {
		sigs = append(sigs, s.signals[id].clone())
	}
	s.mu.RUnlock()

	var pollable []Pollable
	var unpollable []Unpollable
	for _, sig := range sigs {
		cfg, reason := s.classify(sig)
		if reason != "" {
			unpollable = append(unpollable, Unpollable{SignalID: sig.SignalID, Reason: reason})
			continue
		}
		pollable = append(pollable, Pollable{Signal: sig, Config: cfg})
	}
	return pollable, unpollable
}

// Checkpoints returns the checkpoint store.
func (s *Store) Checkpoints() *CheckpointStore { return s.checkpoints }

func (sig Signal) clone() Signal {
	if sig.Latitude != nil {
		v := *sig.Latitude
		sig.Latitude = &v
	}
	if sig.Longitude != nil {
		v := *sig.Longitude
		sig.Longitude = &v
	}
	sig.StartDate = clonePtr(sig.StartDate)
	if sig.Metadata != nil {
		sig.Metadata = cloneJSONObject(sig.Metadata)
	}
	return sig
}

// cloneJSONObject deep-copies a decoded JSON object so callers cannot alias stored state.
func cloneJSONObject(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneJSONValue(v)
	}
	return out
}

func cloneJSONValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return cloneJSONObject(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = cloneJSONValue(e)
		}
		return out
	default:
		return v
	}
}
