package signals

import (
	"slices"
	"time"
)

// FailureKind classifies a recorded failure.
type FailureKind string

// Failure kinds.
const (
	// FailurePoll is a poll that was attempted and failed.
	FailurePoll FailureKind = "poll"
	// FailureConfig is a controller that cannot be polled because of its
	// configuration.
	FailureConfig FailureKind = "config"
)

// Failure history limits (decision 15): whichever is reached first.
const (
	// MaxFailuresPerSignal is the default number of failures kept per signal.
	MaxFailuresPerSignal = 100
	// FailureMaxAge is the default age, measured back from the newest
	// failure recorded for a signal, beyond which failures are dropped.
	FailureMaxAge = 7 * 24 * time.Hour
)

// Failure is one recorded failed poll.
type Failure struct {
	SignalID string
	Method   string
	Kind     FailureKind
	Reason   string
	At       time.Time
}

// PollState is a controller's latest poll state: Python's checkpoint columns.
// LastError is the last error seen, not necessarily a current one.
type PollState struct {
	Mark                    HighWaterMark
	ConsecutiveErrors       int
	ConsecutiveSilentCycles int
	LastError               string
	LastErrorKind           FailureKind
	LastErrorTime           *time.Time
}

// WithFailureHistory sets the failure history limits: at most maxPerSignal
// failures per signal, and none older than maxAge before the newest one.
// Non-positive values keep the defaults.
func WithFailureHistory(maxPerSignal int, maxAge time.Duration) CheckpointOption {
	return func(c *CheckpointStore) {
		if maxPerSignal > 0 {
			c.maxFailures = maxPerSignal
		}
		if maxAge > 0 {
			c.maxFailureAge = maxAge
		}
	}
}

// State returns the poll state for (signalID, method). ok is false when
// nothing has been stored for it.
func (c *CheckpointStore) State(signalID, method string) (PollState, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	st, ok := c.states[checkpointKey{signalID: signalID, method: method}]
	if !ok {
		return PollState{}, false
	}
	return st.clone(), true
}

// RecordFailure records a failed poll: it counts the error, sets the last
// error and appends the failure to the signal's history.
func (c *CheckpointStore) RecordFailure(signalID, method string, kind FailureKind, reason string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := checkpointKey{signalID: signalID, method: method}
	st := c.states[key]
	st.ConsecutiveErrors++
	st.LastError = reason
	st.LastErrorKind = kind
	st.LastErrorTime = cloneTime(&at)
	c.states[key] = st

	// The new failure goes in front so that, among failures with the same
	// At, the one recorded last stays first after the stable sort.
	history := append([]Failure{{
		SignalID: signalID,
		Method:   method,
		Kind:     kind,
		Reason:   reason,
		At:       at,
	}}, c.failures[signalID]...)
	c.failures[signalID] = trimFailures(history, c.maxFailures, c.maxFailureAge)
}

// RecordSuccess records a successful poll: it clears the error count and
// counts a silent cycle unless the mark advanced. LastError is kept.
func (c *CheckpointStore) RecordSuccess(signalID, method string, advanced bool, _ time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := checkpointKey{signalID: signalID, method: method}
	st := c.states[key]
	st.ConsecutiveErrors = 0
	if advanced {
		st.ConsecutiveSilentCycles = 0
	} else {
		st.ConsecutiveSilentCycles++
	}
	c.states[key] = st
}

// Failures returns a copy of the failure history for signalID, newest first.
func (c *CheckpointStore) Failures(signalID string) []Failure {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return slices.Clone(c.failures[signalID])
}

// trimFailures sorts history newest first, keeps at most maxPerSignal entries
// and drops entries older than maxAge before the newest At.
func trimFailures(history []Failure, maxPerSignal int, maxAge time.Duration) []Failure {
	slices.SortStableFunc(history, func(a, b Failure) int { return b.At.Compare(a.At) })
	if len(history) > maxPerSignal {
		clear(history[maxPerSignal:])
		history = history[:maxPerSignal]
	}
	if len(history) == 0 {
		return history
	}
	cutoff := history[0].At.Add(-maxAge)
	keep := len(history)
	for keep > 0 && history[keep-1].At.Before(cutoff) {
		keep--
	}
	clear(history[keep:])
	return history[:keep]
}

func (st PollState) clone() PollState {
	st.Mark = st.Mark.clone()
	st.LastErrorTime = cloneTime(st.LastErrorTime)
	return st
}
