package signals

import (
	"sync"
	"sync/atomic"
)

// ChangeKind is the kind of a signal change.
type ChangeKind int

// Change kinds.
const (
	ChangeAdded ChangeKind = iota + 1
	ChangeUpdated
	ChangeRemoved
)

// ChangeEvent reports a change to one signal.
type ChangeEvent struct {
	Kind     ChangeKind
	SignalID string
}

// Subscription receives change events in write order through a bounded
// buffer. When the buffer is full the event is dropped and the subscription
// is marked overflowed, so a slow subscriber never blocks writers; it should
// then re-read the store.
type Subscription struct {
	store      *Store
	events     chan ChangeEvent
	overflowed atomic.Bool
	closeOnce  sync.Once
}

// Events returns the event channel; it is closed by Close.
func (sub *Subscription) Events() <-chan ChangeEvent { return sub.events }

// Overflowed reports whether any event was dropped.
func (sub *Subscription) Overflowed() bool { return sub.overflowed.Load() }

// Close ends the subscription and closes its channel. It is safe to call more than once.
func (sub *Subscription) Close() {
	sub.closeOnce.Do(func() {
		sub.store.mu.Lock()
		defer sub.store.mu.Unlock()
		delete(sub.store.subs, sub)
		close(sub.events)
	})
}

// Subscribe returns a new change subscription.
func (s *Store) Subscribe() *Subscription {
	sub := &Subscription{store: s, events: make(chan ChangeEvent, s.subBuffer)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subs[sub] = struct{}{}
	return sub
}

// publishLocked delivers ev to every subscriber without blocking. s.mu must be held.
func (s *Store) publishLocked(ev ChangeEvent) {
	for sub := range s.subs {
		select {
		case sub.events <- ev:
		default:
			sub.overflowed.Store(true)
		}
	}
}
