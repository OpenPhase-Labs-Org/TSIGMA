package signals

import (
	"fmt"
	"sync"
	"time"
)

// HighWaterMark is a polling mark for one (signal, method). It mirrors the
// Contract's HighWaterMark fields; a nil time means the field is absent.
type HighWaterMark struct {
	LastFilename       string
	LastFileMtime      *time.Time
	FilesHash          string
	LastEventTimestamp *time.Time
	LastSuccessfulPoll *time.Time
}

type checkpointKey struct {
	signalID string
	method   string
}

// CheckpointStore holds poll state keyed by (signal, method) and a failure
// history per signal.
type CheckpointStore struct {
	mu       sync.RWMutex
	states   map[checkpointKey]PollState
	failures map[string][]Failure
	putErr   error

	maxFailures   int
	maxFailureAge time.Duration
}

// CheckpointOption configures a CheckpointStore.
type CheckpointOption func(*CheckpointStore)

// WithPutError makes every Put fail with err.
func WithPutError(err error) CheckpointOption {
	return func(c *CheckpointStore) { c.putErr = err }
}

// NewCheckpointStore returns an empty CheckpointStore.
func NewCheckpointStore(opts ...CheckpointOption) *CheckpointStore {
	c := &CheckpointStore{
		states:        make(map[checkpointKey]PollState),
		failures:      make(map[string][]Failure),
		maxFailures:   MaxFailuresPerSignal,
		maxFailureAge: FailureMaxAge,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Get returns the mark for (signalID, method). ok is false when no mark is
// stored, which is distinct from a stored zero mark.
func (c *CheckpointStore) Get(signalID, method string) (HighWaterMark, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	st, ok := c.states[checkpointKey{signalID: signalID, method: method}]
	if !ok {
		return HighWaterMark{}, false
	}
	return st.Mark.clone(), true
}

// Put stores the mark for (signalID, method), replacing any earlier mark. The
// other poll state fields are left as they are.
func (c *CheckpointStore) Put(signalID, method string, mark HighWaterMark) error {
	if c.putErr != nil {
		return fmt.Errorf("signals: put checkpoint (%s, %s): %w", signalID, method, c.putErr)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := checkpointKey{signalID: signalID, method: method}
	st := c.states[key]
	st.Mark = mark.clone()
	c.states[key] = st
	return nil
}

// deleteSignal removes every poll state and the failure history for
// signalID (ON DELETE CASCADE).
func (c *CheckpointStore) deleteSignal(signalID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.states {
		if k.signalID == signalID {
			delete(c.states, k)
		}
	}
	delete(c.failures, signalID)
}

func (m HighWaterMark) clone() HighWaterMark {
	m.LastFileMtime = cloneTime(m.LastFileMtime)
	m.LastEventTimestamp = cloneTime(m.LastEventTimestamp)
	m.LastSuccessfulPoll = cloneTime(m.LastSuccessfulPoll)
	return m
}

func cloneTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}
