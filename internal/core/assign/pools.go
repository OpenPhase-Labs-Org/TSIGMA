package assign

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// Pools keeps one assignment Engine per controller type (decision 14). A
// signal is only ever assigned to a poller of its own type: balancing and
// failover happen within a type, and with no poller of that type the signal
// stays unassigned.
//
// A poller id belongs to one pool. Connecting it under another type first
// disconnects it from its old pool, where the Engine keeps it in grace until
// the grace period expires on Tick. Such a stale holder is invisible through
// Pools: Owner reports its signals unowned, Unassigned lists them, Assignment
// reads only the poller's current pool, and deltas the old pool produces for
// it are dropped. Merged Deltas are therefore keyed by poller id without
// clashes.
//
// Pools is safe for concurrent use.
type Pools struct {
	mu         sync.Mutex
	opts       Options
	engines    map[string]*Engine // controller type id -> pool
	pollerType map[string]string  // poller id -> controller type id
	signalType map[string]string  // signal id -> controller type id
}

// NewPools returns an empty Pools whose engines are each built with
// NewEngine(opts) the first time their controller type is used.
func NewPools(opts Options) *Pools {
	return &Pools{
		opts:       opts,
		engines:    map[string]*Engine{},
		pollerType: map[string]string{},
		signalType: map[string]string{},
	}
}

// PollerConnected records a poller connected under controller type typeID.
// A poller last seen under another type is first disconnected from that
// type's pool.
func (p *Pools) PollerConnected(typeID, pollerID string) Deltas {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := Deltas{}
	old, known := p.pollerType[pollerID]
	p.pollerType[pollerID] = typeID
	if known && old != typeID {
		// The only possible error is ErrUnknownPoller: the poller's grace
		// period in the old pool already expired, so there is nothing to
		// remove.
		if d, err := p.engines[old].PollerDisconnected(pollerID); err == nil {
			p.merge(out, old, d)
		}
	}
	p.merge(out, typeID, p.engine(typeID).PollerConnected(pollerID))
	return out
}

// PollerDisconnected records that a connected poller went away. It keeps its
// signals until its pool's grace period expires.
func (p *Pools) PollerDisconnected(pollerID string) (Deltas, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.pollerType[pollerID]
	if !ok {
		return nil, fmt.Errorf("disconnect %q: %w", pollerID, ErrUnknownPoller)
	}
	d, err := p.engines[t].PollerDisconnected(pollerID)
	if err != nil {
		return nil, err
	}
	out := Deltas{}
	p.merge(out, t, d)
	return out, nil
}

// SignalAdded records a pollable signal of controller type typeID. Adding a
// signal Pools already knows is treated as an update, which moves it to
// typeID's pool if its type changed.
func (p *Pools) SignalAdded(typeID, id string, interval time.Duration) Deltas {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.place(typeID, id, interval)
}

// SignalUpdated records a changed pollable signal. A changed controller type
// moves it to that type's pool.
func (p *Pools) SignalUpdated(typeID, id string, interval time.Duration) (Deltas, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.signalType[id]
	if !ok {
		return nil, fmt.Errorf("update %q: %w", id, ErrUnknownSignal)
	}
	if t == typeID {
		d, err := p.engines[t].SignalUpdated(id, interval)
		if err != nil {
			return nil, err
		}
		out := Deltas{}
		p.merge(out, t, d)
		return out, nil
	}
	return p.place(typeID, id, interval), nil
}

// SignalRemoved records a signal that was deleted or is no longer pollable.
func (p *Pools) SignalRemoved(id string) (Deltas, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.signalType[id]
	if !ok {
		return nil, fmt.Errorf("remove %q: %w", id, ErrUnknownSignal)
	}
	d, err := p.engines[t].SignalRemoved(id)
	if err != nil {
		return nil, err
	}
	delete(p.signalType, id)
	out := Deltas{}
	p.merge(out, t, d)
	return out, nil
}

// Tick expires due grace periods in every pool and merges the deltas.
func (p *Pools) Tick() Deltas {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := Deltas{}
	for t, e := range p.engines {
		p.merge(out, t, e.Tick())
	}
	return out
}

// Assignment returns the sorted signal ids held by pollerID in its current
// pool. It returns nil for an unknown or expired poller.
func (p *Pools) Assignment(pollerID string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.pollerType[pollerID]
	if !ok {
		return nil
	}
	return p.engines[t].Assignment(pollerID)
}

// Unassigned returns the sorted ids of signals, across every pool, held by
// no poller of their own type.
func (p *Pools) Unassigned() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for id := range p.signalType {
		if _, ok := p.owner(id); !ok {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// Owner returns the poller of the signal's own type holding it, connected
// or inside its grace period. ok is false when the signal is unknown or
// unassigned.
func (p *Pools) Owner(id string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.owner(id)
}

// owner is Owner with p.mu held. A holder that has since moved to another
// pool does not count.
func (p *Pools) owner(id string) (string, bool) {
	t, ok := p.signalType[id]
	if !ok {
		return "", false
	}
	o, ok := p.engines[t].Owner(id)
	if !ok || p.pollerType[o] != t {
		return "", false
	}
	return o, true
}

// place adds the signal to typeID's pool, first removing it from the pool of
// any other type it was in. p.mu is held.
func (p *Pools) place(typeID, id string, interval time.Duration) Deltas {
	out := Deltas{}
	if old, ok := p.signalType[id]; ok && old != typeID {
		// signalType says the old pool knows the signal, so the only error,
		// ErrUnknownSignal, cannot occur; on it there is nothing to remove.
		if d, err := p.engines[old].SignalRemoved(id); err == nil {
			p.merge(out, old, d)
		}
	}
	p.signalType[id] = typeID
	p.merge(out, typeID, p.engine(typeID).SignalAdded(id, interval))
	return out
}

// engine returns typeID's pool, building it on first use. p.mu is held.
func (p *Pools) engine(typeID string) *Engine {
	e, ok := p.engines[typeID]
	if !ok {
		e = NewEngine(p.opts)
		p.engines[typeID] = e
	}
	return e
}

// merge copies into out the deltas pool typeID produced for its own
// pollers, dropping those for a stale holder that has moved to another
// pool. p.mu is held.
func (p *Pools) merge(out Deltas, typeID string, d Deltas) {
	for id, delta := range d {
		if p.pollerType[id] == typeID {
			out[id] = delta
		}
	}
}
