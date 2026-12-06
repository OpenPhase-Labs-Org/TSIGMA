// Package marks is the core's high-water mark policy.
//
// The core keeps every high-water mark (ADR-0009). A poller reports marks as
// it polls and on reconnect; the Policy decides which reports are stored:
//   - the signal must exist (else an error wrapping signals.ErrNotFound);
//   - the reporting poller must hold the signal, either as its current
//     assignee or inside its grace period (else ErrNotOwner);
//   - the mark must be strictly later than the stored one by
//     last_event_timestamp, or none is stored; an older or equal mark is
//     ignored, not an error, so no mark ever regresses;
//   - a last_event_timestamp later than Options.Clock.Now() is capped to now;
//   - last_successful_poll is set to now on every accepted mark.
//
// Marks are kept only in the shared signals.CheckpointStore; Mark reads it
// back so the assignment carries the same mark the core holds.
package marks

import (
	"errors"
	"fmt"
	"sync"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

// ErrNotOwner is returned when a poller reports a mark for a signal it does
// not hold.
var ErrNotOwner = errors.New("marks: poller does not hold signal")

// Owners answers whether a poller holds a signal: it is the signal's current
// assignee, or a disconnected poller whose grace period has not expired.
type Owners interface {
	Holds(pollerID, signalID string) bool
}

// Signals answers whether a signal exists.
type Signals interface {
	Exists(signalID string) bool
}

// Options configures a Policy.
type Options struct {
	// Clock is the time source for capping and last_successful_poll; nil
	// means clock.Real().
	Clock clock.Clock
	// Checkpoints is the shared mark store (signals.Store.Checkpoints());
	// required.
	Checkpoints *signals.CheckpointStore
	// Owners answers signal ownership; required.
	Owners Owners
	// Signals answers signal existence; required.
	Signals Signals
}

// Policy decides whether reported high-water marks are accepted. It is safe
// for concurrent use.
type Policy struct {
	mu      sync.Mutex
	clock   clock.Clock
	store   *signals.CheckpointStore
	owners  Owners
	signals Signals
}

// NewPolicy returns a Policy configured by opts, with a nil Clock replaced
// by clock.Real().
func NewPolicy(opts Options) *Policy {
	if opts.Clock == nil {
		opts.Clock = clock.Real()
	}
	return &Policy{
		clock:   opts.Clock,
		store:   opts.Checkpoints,
		owners:  opts.Owners,
		signals: opts.Signals,
	}
}

// Report handles a mark reported by pollerID for (signalID, method). It
// returns true when the mark was stored, false with a nil error when the
// mark was not later than the stored one, and an error when the signal is
// unknown, the poller does not hold it, or the store fails.
func (p *Policy) Report(pollerID, signalID, method string, mark signals.HighWaterMark) (bool, error) {
	if !p.signals.Exists(signalID) {
		return false, fmt.Errorf("marks: report for signal %s: %w", signalID, signals.ErrNotFound)
	}
	if !p.owners.Holds(pollerID, signalID) {
		return false, fmt.Errorf("marks: report from poller %s for signal %s: %w", pollerID, signalID, ErrNotOwner)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.clock.Now()
	if ts := mark.LastEventTimestamp; ts != nil && ts.After(now) {
		capped := now
		mark.LastEventTimestamp = &capped
	}
	if stored, ok := p.store.Get(signalID, method); ok && !isLater(mark, stored) {
		return false, nil
	}
	polled := now
	mark.LastSuccessfulPoll = &polled
	if err := p.store.Put(signalID, method, mark); err != nil {
		return false, err
	}
	return true, nil
}

// Mark returns the mark the core holds for (signalID, method); ok is false
// when none is stored. It is the source for the assignment's mark.
func (p *Policy) Mark(signalID, method string) (signals.HighWaterMark, bool) {
	return p.store.Get(signalID, method)
}

// isLater reports whether next's last_event_timestamp is strictly later than
// stored's. A stored mark without a timestamp is superseded by any timestamp;
// a next mark without one never supersedes.
func isLater(next, stored signals.HighWaterMark) bool {
	if next.LastEventTimestamp == nil {
		return false
	}
	if stored.LastEventTimestamp == nil {
		return true
	}
	return next.LastEventTimestamp.After(*stored.LastEventTimestamp)
}
