// Package assign is the core's controller-to-poller assignment engine.
//
// The engine is pure state: it takes poller connected/disconnected, signal
// added/updated/removed and Tick inputs, and returns per-poller assignment
// deltas. It starts no goroutines and arms no timers; grace periods expire
// when an input (usually Tick) observes Options.Clock.Now() at or past the
// deadline.
//
// Signals are placed through a fixed set of hash slots (ADR-0009). A
// signal's slot is SlotOf(id, slots), the FNV-1a 32-bit hash of its id mod
// the slot count, and its poller is the slot's owner. The engine assigns
// slots, not signals, to pollers. A slot's weight is the sum over its
// signals of 1/interval-in-seconds, the polls per second it costs.
//
// Slots move only when a poller connects or a grace period expires:
//   - A connecting poller takes every unowned slot, so the first poller
//     takes them all.
//   - A new poller then takes load in two steps. Weight: slots move to it
//     from the most-loaded pollers, heaviest slot first, while a move lowers
//     the weight spread between it and the giver. Count: zero-weight slots
//     move to it from the pollers owning the most slots, while a move lowers
//     the slot-count spread. Ties go to the lower slot number, then the
//     lower poller id. Pollers connected before any signal exists therefore
//     share the empty slots evenly, and signals added later spread by hash.
//   - A poller reconnecting within its grace period moves nothing.
//   - When a grace period expires, the expired poller's slots go one at a
//     time, heaviest first, to the connected poller with the least weight
//     (ties: fewer slots, then lower id). With no connected poller left they
//     become unowned, and their signals unassigned, until one connects.
//
// Adding, updating or removing a signal moves no slot. Balancing is
// therefore only as even as the slots: a slot's weight drifts as signals are
// added or change interval, and is corrected only on a connect or expiry.
//
// Invariants kept after every input: every signal is held by at most one
// poller, its slot's owner, and a disconnected poller inside its grace
// period keeps the slots it held. Placement is deterministic: the same
// sequence of inputs gives the same assignment.
package assign

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock"
)

// DefaultGracePeriod is how long a disconnected poller keeps its signals
// before they are reassigned (decision 5).
const DefaultGracePeriod = 30 * time.Second

// DefaultSlots is the default number of hash slots.
const DefaultSlots = 1024

// ErrUnknownPoller is returned for a poller id the engine does not know.
var ErrUnknownPoller = errors.New("assign: unknown poller")

// ErrUnknownSignal is returned for a signal id the engine does not know.
var ErrUnknownSignal = errors.New("assign: unknown signal")

// Options configures an Engine. The zero value is usable.
type Options struct {
	// Clock is the time source for grace deadlines; nil means clock.Real().
	Clock clock.Clock
	// GracePeriod is how long a disconnected poller keeps its signals;
	// zero or negative means DefaultGracePeriod.
	GracePeriod time.Duration
	// Slots is the number of hash slots; zero or negative means
	// DefaultSlots.
	Slots int
}

// Delta is one poller's assignment change. Each slice holds signal ids,
// sorted; a nil slice means no change of that kind.
type Delta struct {
	Added   []string
	Updated []string
	Removed []string
}

// Deltas maps poller id to its Delta. Pollers with no change are omitted.
// Deltas are produced for every poller the engine still knows, connected or
// inside its grace period; a poller whose grace period has expired gets none.
type Deltas map[string]Delta

type pollerState struct {
	connected bool
	deadline  time.Time // grace deadline; meaningful only when !connected
}

// Engine assigns signals to pollers. It is safe for concurrent use.
type Engine struct {
	mu        sync.Mutex
	clock     clock.Clock
	grace     time.Duration
	slots     int
	pollers   map[string]*pollerState
	interval  map[string]time.Duration // signal id -> poll interval
	owner     map[string]string        // signal id -> poller id; absent = unassigned
	slotOwner []string                 // slot -> poller id; "" = unowned
	slotIv    []map[time.Duration]int  // slot -> poll interval -> signal count
}

// NewEngine returns an Engine configured by opts, with zero-value fields
// replaced by their documented defaults.
func NewEngine(opts Options) *Engine {
	if opts.Clock == nil {
		opts.Clock = clock.Real()
	}
	if opts.GracePeriod <= 0 {
		opts.GracePeriod = DefaultGracePeriod
	}
	if opts.Slots <= 0 {
		opts.Slots = DefaultSlots
	}
	return &Engine{
		clock:     opts.Clock,
		grace:     opts.GracePeriod,
		slots:     opts.Slots,
		pollers:   map[string]*pollerState{},
		interval:  map[string]time.Duration{},
		owner:     map[string]string{},
		slotOwner: make([]string, opts.Slots),
		slotIv:    make([]map[time.Duration]int, opts.Slots),
	}
}

// PollerConnected records a connected poller. Any unowned slots go to it. A
// poller reconnecting within its grace period keeps the slots it held and
// moves nothing else; a new poller takes a share of the load and of the
// empty slots.
func (e *Engine) PollerConnected(id string) Deltas {
	e.mu.Lock()
	defer e.mu.Unlock()
	before := e.snapshot()
	e.expire(e.clock.Now())
	p, known := e.pollers[id]
	if known {
		p.connected = true
		p.deadline = time.Time{}
	} else {
		e.pollers[id] = &pollerState{connected: true}
	}
	for s, o := range e.slotOwner {
		if o == "" {
			e.slotOwner[s] = id
		}
	}
	if !known {
		e.rebalance(id)
	}
	e.reown()
	return e.diff(before, nil, nil)
}

// PollerDisconnected records that a connected poller went away. It keeps
// its slots until the grace period expires, so nothing moves now.
func (e *Engine) PollerDisconnected(id string) (Deltas, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.pollers[id]
	if !ok {
		return nil, fmt.Errorf("disconnect %q: %w", id, ErrUnknownPoller)
	}
	now, before, scope := e.begin()
	e.expire(now)
	if p.connected {
		p.connected = false
		p.deadline = now.Add(e.grace)
	}
	return e.diff(before, nil, scope), nil
}

// SignalAdded records a new pollable signal with its poll interval. It goes
// to its slot's owner, or stays unassigned if the slot has none. Adding a
// signal the engine already knows is treated as an update.
func (e *Engine) SignalAdded(id string, interval time.Duration) Deltas {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.interval[id]; ok {
		return e.update(id, interval)
	}
	now, before, scope := e.begin(id)
	e.expire(now)
	e.addSignal(id, interval)
	if o := e.slotOwner[SlotOf(id, e.slots)]; o != "" {
		e.owner[id] = o
	}
	return e.diff(before, nil, scope)
}

// SignalUpdated records a changed pollable signal. Its current poller gets
// an Updated delta; the signal stays in its slot, so nothing moves.
func (e *Engine) SignalUpdated(id string, interval time.Duration) (Deltas, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.interval[id]; !ok {
		return nil, fmt.Errorf("update %q: %w", id, ErrUnknownSignal)
	}
	return e.update(id, interval), nil
}

// SignalRemoved records a signal that was deleted or is no longer pollable.
// Its poller gets a Removed delta.
func (e *Engine) SignalRemoved(id string) (Deltas, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.interval[id]; !ok {
		return nil, fmt.Errorf("remove %q: %w", id, ErrUnknownSignal)
	}
	now, before, scope := e.begin(id)
	e.expire(now)
	e.removeSignal(id)
	delete(e.owner, id)
	return e.diff(before, nil, scope), nil
}

// Tick expires every grace period whose deadline is at or before
// Options.Clock.Now() and spreads the expired pollers' slots over the
// connected pollers.
func (e *Engine) Tick() Deltas {
	e.mu.Lock()
	defer e.mu.Unlock()
	now, before, scope := e.begin()
	e.expire(now)
	return e.diff(before, nil, scope)
}

// Assignment returns the sorted signal ids held by pollerID, including a
// disconnected poller still inside its grace period. It returns nil for an
// unknown or expired poller.
func (e *Engine) Assignment(pollerID string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for s, p := range e.owner {
		if p == pollerID {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Unassigned returns the sorted ids of signals held by no poller.
func (e *Engine) Unassigned() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for s := range e.interval {
		if _, ok := e.owner[s]; !ok {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Owner returns the poller holding a signal, connected or inside its grace
// period. ok is false when the signal is unknown or unassigned.
func (e *Engine) Owner(id string) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.owner[id]
	return p, ok
}

// SlotOf returns the hash slot of a signal id: the FNV-1a 32-bit hash of id
// mod slots. slots must be positive.
func SlotOf(id string, slots int) int {
	h := uint32(fnv32Offset)
	for i := 0; i < len(id); i++ {
		h ^= uint32(id[i])
		h *= fnv32Prime
	}
	return int(h % uint32(slots))
}

// FNV-1a 32-bit parameters.
const (
	fnv32Offset = 2166136261
	fnv32Prime  = 16777619
)

// update applies a signal change; the caller holds e.mu and has checked the
// signal exists.
func (e *Engine) update(id string, interval time.Duration) Deltas {
	now, before, scope := e.begin(id)
	e.expire(now)
	e.removeSignal(id)
	e.addSignal(id, interval)
	return e.diff(before, map[string]bool{id: true}, scope)
}

// addSignal records a signal's interval and counts it in its slot.
func (e *Engine) addSignal(id string, interval time.Duration) {
	e.interval[id] = interval
	s := SlotOf(id, e.slots)
	if e.slotIv[s] == nil {
		e.slotIv[s] = map[time.Duration]int{}
	}
	e.slotIv[s][interval]++
}

// removeSignal forgets a known signal's interval and its slot count.
func (e *Engine) removeSignal(id string) {
	s := SlotOf(id, e.slots)
	iv := e.interval[id]
	delete(e.interval, id)
	if e.slotIv[s][iv]--; e.slotIv[s][iv] <= 0 {
		delete(e.slotIv[s], iv)
	}
}

// snapshot copies the current owner map.
func (e *Engine) snapshot() map[string]string {
	out := make(map[string]string, len(e.owner))
	for s, p := range e.owner {
		out[s] = p
	}
	return out
}

// begin reads the clock once and returns it with the owners an input diffs
// against and the scope to pass to diff. When a grace period is due, expiry
// may move any signal, so it is every owner and a nil (full) scope;
// otherwise it is only ids, the signals the input itself touches, which
// keeps a single-signal input from copying the whole owner map.
func (e *Engine) begin(ids ...string) (time.Time, map[string]string, []string) {
	now := e.clock.Now()
	for _, p := range e.pollers {
		if !p.connected && !now.Before(p.deadline) {
			return now, e.snapshot(), nil
		}
	}
	before := make(map[string]string, len(ids))
	for _, id := range ids {
		if p, ok := e.owner[id]; ok {
			before[id] = p
		}
	}
	return now, before, append([]string{}, ids...)
}

// reown sets every signal's owner to its slot's owner.
func (e *Engine) reown() {
	for s := range e.interval {
		if o := e.slotOwner[SlotOf(s, e.slots)]; o != "" {
			e.owner[s] = o
		} else {
			delete(e.owner, s)
		}
	}
}

// expire drops every disconnected poller whose grace deadline is at or
// before now and hands its slots, heaviest first, each to the connected poller with
// the least weight. With no connected poller the slots become unowned.
func (e *Engine) expire(now time.Time) {
	gone := map[string]bool{}
	for id, p := range e.pollers {
		if !p.connected && !now.Before(p.deadline) {
			gone[id] = true
		}
	}
	if len(gone) == 0 {
		return
	}
	var freed []int
	for s, o := range e.slotOwner {
		if gone[o] {
			freed = append(freed, s)
			e.slotOwner[s] = ""
		}
	}
	for id := range gone {
		delete(e.pollers, id)
	}
	live := e.connected()
	if len(live) > 0 {
		w := e.weights()
		loads, counts := e.loads(w)
		sort.SliceStable(freed, func(i, j int) bool { return w[freed[i]] > w[freed[j]] })
		for _, s := range freed {
			dst := lightest(live, loads, counts)
			e.slotOwner[s] = dst
			loads[dst] += w[s]
			counts[dst]++
		}
	}
	e.reown()
}

// rebalance moves slots from the other connected pollers to the new poller
// p: first by weight, then zero-weight slots by count.
func (e *Engine) rebalance(p string) {
	w := e.weights()
	loads, counts := e.loads(w)
	move := func(s int) {
		src := e.slotOwner[s]
		e.slotOwner[s] = p
		loads[src] -= w[s]
		loads[p] += w[s]
		counts[src]--
		counts[p]++
	}
	// Weight: take the heaviest slot that lowers the spread between p and
	// its giver, preferring the most-loaded giver.
	for {
		best := -1
		for s, o := range e.slotOwner {
			if o == p || o == "" || !e.pollers[o].connected || w[s] <= 0 || loads[p]+w[s] >= loads[o] {
				continue
			}
			if best < 0 || heavierGiver(s, best, w, loads, e.slotOwner) {
				best = s
			}
		}
		if best < 0 {
			break
		}
		move(best)
	}
	// Count: take zero-weight slots from the pollers owning the most.
	for {
		best := -1
		for s, o := range e.slotOwner {
			if o == p || o == "" || !e.pollers[o].connected || w[s] != 0 || counts[o]-counts[p] <= 1 {
				continue
			}
			if best < 0 || moreSlots(o, e.slotOwner[best], counts) {
				best = s
			}
		}
		if best < 0 {
			break
		}
		move(best)
	}
}

// heavierGiver reports whether slot a is a better weight-step move than
// slot b: its owner is more loaded (ties: lower id), then the slot is
// heavier. Equal candidates keep the lower slot number, which the caller
// scans first.
func heavierGiver(a, b int, w []float64, loads map[string]float64, owner []string) bool {
	oa, ob := owner[a], owner[b]
	if loads[oa] != loads[ob] {
		return loads[oa] > loads[ob]
	}
	if oa != ob {
		return oa < ob
	}
	return w[a] > w[b]
}

// moreSlots reports whether poller a is a better count-step giver than b:
// it owns more slots, ties broken by the lower id.
func moreSlots(a, b string, counts map[string]int) bool {
	if counts[a] != counts[b] {
		return counts[a] > counts[b]
	}
	return a < b
}

// lightest returns the poller in live with the least weight, ties broken by
// fewer slots, then the lowest id (live is sorted).
func lightest(live []string, loads map[string]float64, counts map[string]int) string {
	best := live[0]
	for _, p := range live[1:] {
		if loads[p] < loads[best] || (loads[p] == loads[best] && counts[p] < counts[best]) {
			best = p
		}
	}
	return best
}

// weights returns each slot's weight: the sum over its signals of
// 1/interval-in-seconds. Intervals are summed in sorted order so the result
// does not depend on map order; a non-positive interval weighs nothing.
func (e *Engine) weights() []float64 {
	out := make([]float64, e.slots)
	for s, ivs := range e.slotIv {
		keys := make([]time.Duration, 0, len(ivs))
		for iv := range ivs {
			keys = append(keys, iv)
		}
		slices.Sort(keys)
		for _, iv := range keys {
			if iv > 0 {
				out[s] += float64(ivs[iv]) / iv.Seconds()
			}
		}
	}
	return out
}

// loads returns the summed slot weight and slot count of each connected
// poller, summed in slot order.
func (e *Engine) loads(w []float64) (map[string]float64, map[string]int) {
	loads := map[string]float64{}
	counts := map[string]int{}
	for _, p := range e.connected() {
		loads[p] = 0
		counts[p] = 0
	}
	for s, o := range e.slotOwner {
		if _, live := loads[o]; live {
			loads[o] += w[s]
			counts[o]++
		}
	}
	return loads, counts
}

// connected returns the sorted ids of connected pollers.
func (e *Engine) connected() []string {
	var out []string
	for id, p := range e.pollers {
		if p.connected {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// diff builds the per-poller deltas between before and the current owner
// map. A signal in updated that kept its poller yields an Updated entry.
// Only pollers the engine still knows receive deltas. A non-nil scope
// limits the comparison to those signal ids, and before must then hold only
// them; a nil scope compares every signal.
func (e *Engine) diff(before map[string]string, updated map[string]bool, scope []string) Deltas {
	out := Deltas{}
	edit := func(poller string, f func(*Delta)) {
		if _, known := e.pollers[poller]; !known {
			return
		}
		d := out[poller]
		f(&d)
		out[poller] = d
	}
	for s, old := range before {
		if now, ok := e.owner[s]; !ok || now != old {
			edit(old, func(d *Delta) { d.Removed = append(d.Removed, s) })
		}
	}
	added := func(s, now string) {
		old, ok := before[s]
		switch {
		case !ok || old != now:
			edit(now, func(d *Delta) { d.Added = append(d.Added, s) })
		case updated[s]:
			edit(now, func(d *Delta) { d.Updated = append(d.Updated, s) })
		}
	}
	if scope == nil {
		for s, now := range e.owner {
			added(s, now)
		}
	} else {
		for _, s := range scope {
			if now, ok := e.owner[s]; ok {
				added(s, now)
			}
		}
	}
	for p, d := range out {
		sort.Strings(d.Added)
		sort.Strings(d.Updated)
		sort.Strings(d.Removed)
		out[p] = d
	}
	return out
}
