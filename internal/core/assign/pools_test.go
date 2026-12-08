package assign

// ASSUMPTIONS:
// - clocktest.NewFake() returns a value that satisfies clock.Clock and has a method Advance(time.Duration)
//   with no return value.
// - With exactly one connected poller in a pool, the Engine assigns every signal of that pool to it.
// - A poller disconnected within its grace period keeps its signals; after DefaultGracePeriod has
//   elapsed, Tick() releases them and they appear in Unassigned().
// - When a signal leaves a poller, the Engine reports it in that poller's Delta.Removed; when a
//   signal arrives at a poller, it is reported in that poller's Delta.Added.
// - Helpers from engine_test.go are not reused because their exact signatures are not stated;
//   pools-prefixed helpers are defined here instead.

import (
	"errors"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock/clocktest"
)

const (
	poolsTypeA    = "maxtime"
	poolsTypeB    = "mccain"
	poolsInterval = time.Minute
)

func newPoolsForTest(t *testing.T) (*Pools, func(time.Duration)) {
	t.Helper()
	fc := clocktest.NewFake()
	p := NewPools(Options{Clock: fc})
	if p == nil {
		t.Fatal("NewPools returned nil")
	}
	return p, fc.Advance
}

func poolsSorted(ids []string) []string {
	out := slices.Clone(ids)
	sort.Strings(out)
	return out
}

func poolsSameIDs(t *testing.T, what string, got, want []string) {
	t.Helper()
	g := poolsSorted(got)
	w := poolsSorted(want)
	if len(g) == 0 && len(w) == 0 {
		return
	}
	if !slices.Equal(g, w) {
		t.Fatalf("%s = %v, want %v", what, g, w)
	}
}

func poolsWantOwner(t *testing.T, p *Pools, sig, want string) {
	t.Helper()
	got, ok := p.Owner(sig)
	if !ok || got != want {
		t.Fatalf("Owner(%q) = (%q, %v), want (%q, true)", sig, got, ok, want)
	}
}

func poolsWantNoOwner(t *testing.T, p *Pools, sig string) {
	t.Helper()
	if got, ok := p.Owner(sig); ok {
		t.Fatalf("Owner(%q) = (%q, true), want unowned", sig, got)
	}
}

func poolsExpire(t *testing.T, p *Pools, advance func(time.Duration)) Deltas {
	t.Helper()
	advance(DefaultGracePeriod + time.Second)
	return p.Tick()
}

func TestPoolsAssignWithinType(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa")
	p.PollerConnected(poolsTypeB, "pb")
	p.SignalAdded(poolsTypeA, "a1", poolsInterval)
	p.SignalAdded(poolsTypeA, "a2", poolsInterval)
	p.SignalAdded(poolsTypeB, "b1", poolsInterval)

	poolsWantOwner(t, p, "a1", "pa")
	poolsWantOwner(t, p, "a2", "pa")
	poolsWantOwner(t, p, "b1", "pb")
	poolsSameIDs(t, "Assignment(pa)", p.Assignment("pa"), []string{"a1", "a2"})
	poolsSameIDs(t, "Assignment(pb)", p.Assignment("pb"), []string{"b1"})
	poolsSameIDs(t, "Unassigned", p.Unassigned(), nil)
}

func TestPoolsNoPollerOfType(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa")
	p.SignalAdded(poolsTypeB, "b1", poolsInterval)

	poolsWantNoOwner(t, p, "b1")
	poolsSameIDs(t, "Unassigned", p.Unassigned(), []string{"b1"})
	poolsSameIDs(t, "Assignment(pa)", p.Assignment("pa"), nil)
}

func TestPoolsLatePollerGetsType(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.SignalAdded(poolsTypeA, "a1", poolsInterval)
	p.SignalAdded(poolsTypeB, "b1", poolsInterval)

	d := p.PollerConnected(poolsTypeA, "pa")
	if got := d["pa"].Added; !slices.Contains(got, "a1") {
		t.Fatalf("PollerConnected deltas[pa].Added = %v, want a1", got)
	}
	if slices.Contains(d["pa"].Added, "b1") {
		t.Fatalf("PollerConnected deltas[pa].Added = %v, must not contain b1", d["pa"].Added)
	}
	poolsWantOwner(t, p, "a1", "pa")
	poolsWantNoOwner(t, p, "b1")
	poolsSameIDs(t, "Unassigned", p.Unassigned(), []string{"b1"})
}

func TestPoolsConnectEmptyType(t *testing.T) {
	p, _ := newPoolsForTest(t)
	d := p.PollerConnected(poolsTypeA, "pa")
	if len(d["pa"].Added) != 0 || len(d["pa"].Updated) != 0 || len(d["pa"].Removed) != 0 {
		t.Fatalf("PollerConnected on empty pool deltas = %v, want no changes", d)
	}
	poolsSameIDs(t, "Assignment(pa)", p.Assignment("pa"), nil)
}

func TestPoolsGraceThenUnassigned(t *testing.T) {
	p, fc := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa")
	p.PollerConnected(poolsTypeB, "pb")
	p.SignalAdded(poolsTypeA, "a1", poolsInterval)

	if _, err := p.PollerDisconnected("pa"); err != nil {
		t.Fatalf("PollerDisconnected(pa): %v", err)
	}
	poolsWantOwner(t, p, "a1", "pa")

	poolsExpire(t, p, fc)

	poolsWantNoOwner(t, p, "a1")
	poolsSameIDs(t, "Unassigned", p.Unassigned(), []string{"a1"})
	poolsSameIDs(t, "Assignment(pb)", p.Assignment("pb"), nil)
}

func TestPoolsFailoverWithinType(t *testing.T) {
	p, fc := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa1")
	p.SignalAdded(poolsTypeA, "a1", poolsInterval)
	p.PollerConnected(poolsTypeB, "pb")
	p.PollerConnected(poolsTypeA, "pa2")

	owner, ok := p.Owner("a1")
	if !ok {
		t.Fatal("Owner(a1) unowned with two type-A pollers")
	}
	if owner == "pb" {
		t.Fatal("Owner(a1) = pb, a poller of another type")
	}
	if _, err := p.PollerDisconnected(owner); err != nil {
		t.Fatalf("PollerDisconnected(%s): %v", owner, err)
	}
	poolsExpire(t, p, fc)

	other := "pa1"
	if owner == "pa1" {
		other = "pa2"
	}
	poolsWantOwner(t, p, "a1", other)
	poolsSameIDs(t, "Assignment(pb)", p.Assignment("pb"), nil)
}

func TestPoolsUpdateMovesType(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa")
	p.PollerConnected(poolsTypeB, "pb")
	p.SignalAdded(poolsTypeA, "s1", poolsInterval)
	poolsWantOwner(t, p, "s1", "pa")

	d, err := p.SignalUpdated(poolsTypeB, "s1", poolsInterval)
	if err != nil {
		t.Fatalf("SignalUpdated(s1 -> B): %v", err)
	}
	poolsWantOwner(t, p, "s1", "pb")
	poolsSameIDs(t, "Assignment(pa)", p.Assignment("pa"), nil)
	poolsSameIDs(t, "Assignment(pb)", p.Assignment("pb"), []string{"s1"})

	if !slices.Contains(d["pa"].Removed, "s1") {
		t.Fatalf("deltas[pa].Removed = %v, want s1", d["pa"].Removed)
	}
	if !slices.Contains(d["pb"].Added, "s1") {
		t.Fatalf("deltas[pb].Added = %v, want s1", d["pb"].Added)
	}
}

func TestPoolsUpdateToEmptyType(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa")
	p.SignalAdded(poolsTypeA, "s1", poolsInterval)

	if _, err := p.SignalUpdated(poolsTypeB, "s1", poolsInterval); err != nil {
		t.Fatalf("SignalUpdated(s1 -> B): %v", err)
	}
	poolsWantNoOwner(t, p, "s1")
	poolsSameIDs(t, "Assignment(pa)", p.Assignment("pa"), nil)
	poolsSameIDs(t, "Unassigned", p.Unassigned(), []string{"s1"})
}

func TestPoolsUpdateSameType(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa")
	p.SignalAdded(poolsTypeA, "s1", poolsInterval)

	if _, err := p.SignalUpdated(poolsTypeA, "s1", 2*poolsInterval); err != nil {
		t.Fatalf("SignalUpdated(s1, same type): %v", err)
	}
	poolsWantOwner(t, p, "s1", "pa")
	poolsSameIDs(t, "Assignment(pa)", p.Assignment("pa"), []string{"s1"})
}

func TestPoolsAddedOtherTypeMoves(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa")
	p.PollerConnected(poolsTypeB, "pb")
	p.SignalAdded(poolsTypeA, "s1", poolsInterval)
	p.SignalAdded(poolsTypeB, "s1", poolsInterval)

	poolsWantOwner(t, p, "s1", "pb")
	poolsSameIDs(t, "Assignment(pa)", p.Assignment("pa"), nil)
}

func TestPoolsReconnectOtherType(t *testing.T) {
	p, fc := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "px")
	p.SignalAdded(poolsTypeA, "a1", poolsInterval)
	p.SignalAdded(poolsTypeB, "b1", poolsInterval)
	poolsWantOwner(t, p, "a1", "px")

	p.PollerConnected(poolsTypeB, "px")

	poolsWantOwner(t, p, "b1", "px")
	poolsSameIDs(t, "Assignment(px)", p.Assignment("px"), []string{"b1"})
	if got, ok := p.Owner("a1"); ok && got == "px" {
		t.Fatal("Owner(a1) = px after px moved to type B")
	}

	poolsExpire(t, p, fc)

	poolsWantNoOwner(t, p, "a1")
	poolsWantOwner(t, p, "b1", "px")
	poolsSameIDs(t, "Unassigned", p.Unassigned(), []string{"a1"})
	poolsSameIDs(t, "Assignment(px)", p.Assignment("px"), []string{"b1"})
}

func TestPoolsReconnectedDisconnect(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "px")
	p.PollerConnected(poolsTypeB, "px")
	p.SignalAdded(poolsTypeB, "b1", poolsInterval)

	if _, err := p.PollerDisconnected("px"); err != nil {
		t.Fatalf("PollerDisconnected(px): %v", err)
	}
	poolsWantOwner(t, p, "b1", "px")
}

func TestPoolsRemoveSignal(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa")
	p.SignalAdded(poolsTypeA, "a1", poolsInterval)
	p.SignalAdded(poolsTypeA, "a2", poolsInterval)

	d, err := p.SignalRemoved("a1")
	if err != nil {
		t.Fatalf("SignalRemoved(a1): %v", err)
	}
	if !slices.Contains(d["pa"].Removed, "a1") {
		t.Fatalf("deltas[pa].Removed = %v, want a1", d["pa"].Removed)
	}
	poolsWantNoOwner(t, p, "a1")
	poolsSameIDs(t, "Assignment(pa)", p.Assignment("pa"), []string{"a2"})
	poolsSameIDs(t, "Unassigned", p.Unassigned(), nil)

	if _, err := p.SignalRemoved("a1"); !errors.Is(err, ErrUnknownSignal) {
		t.Fatalf("second SignalRemoved(a1) err = %v, want ErrUnknownSignal", err)
	}
}

func TestPoolsUnknownIDErrors(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa")
	p.SignalAdded(poolsTypeA, "a1", poolsInterval)

	if _, err := p.PollerDisconnected("nope"); !errors.Is(err, ErrUnknownPoller) {
		t.Fatalf("PollerDisconnected(nope) err = %v, want ErrUnknownPoller", err)
	}
	if _, err := p.SignalUpdated(poolsTypeA, "nope", poolsInterval); !errors.Is(err, ErrUnknownSignal) {
		t.Fatalf("SignalUpdated(nope) err = %v, want ErrUnknownSignal", err)
	}
	if _, err := p.SignalUpdated(poolsTypeB, "nope", poolsInterval); !errors.Is(err, ErrUnknownSignal) {
		t.Fatalf("SignalUpdated(B, nope) err = %v, want ErrUnknownSignal", err)
	}
	if _, err := p.SignalRemoved("nope"); !errors.Is(err, ErrUnknownSignal) {
		t.Fatalf("SignalRemoved(nope) err = %v, want ErrUnknownSignal", err)
	}
}

func TestPoolsUnknownLookups(t *testing.T) {
	p, _ := newPoolsForTest(t)
	poolsWantNoOwner(t, p, "nope")
	if got := p.Assignment("nope"); len(got) != 0 {
		t.Fatalf("Assignment(nope) = %v, want empty", got)
	}
	if got := p.Unassigned(); len(got) != 0 {
		t.Fatalf("Unassigned() on empty pools = %v, want empty", got)
	}
	if d := p.Tick(); len(d) != 0 {
		t.Fatalf("Tick() on empty pools = %v, want empty", d)
	}
}

func TestPoolsUnassignedSortedAll(t *testing.T) {
	p, _ := newPoolsForTest(t)
	p.SignalAdded(poolsTypeB, "z9", poolsInterval)
	p.SignalAdded(poolsTypeA, "m5", poolsInterval)
	p.SignalAdded(poolsTypeB, "c3", poolsInterval)
	p.SignalAdded(poolsTypeA, "a1", poolsInterval)

	got := p.Unassigned()
	want := []string{"a1", "c3", "m5", "z9"}
	if !slices.Equal(got, want) {
		t.Fatalf("Unassigned() = %v, want %v (sorted across pools)", got, want)
	}
}

func TestPoolsTickMergesDeltas(t *testing.T) {
	p, fc := newPoolsForTest(t)
	p.PollerConnected(poolsTypeA, "pa1")
	p.PollerConnected(poolsTypeB, "pb1")
	p.SignalAdded(poolsTypeA, "a1", poolsInterval)
	p.SignalAdded(poolsTypeB, "b1", poolsInterval)
	p.PollerConnected(poolsTypeA, "pa2")
	p.PollerConnected(poolsTypeB, "pb2")

	ownerA, okA := p.Owner("a1")
	ownerB, okB := p.Owner("b1")
	if !okA || !okB {
		t.Fatalf("Owner(a1) ok=%v, Owner(b1) ok=%v, want both owned", okA, okB)
	}
	if _, err := p.PollerDisconnected(ownerA); err != nil {
		t.Fatalf("PollerDisconnected(%s): %v", ownerA, err)
	}
	if _, err := p.PollerDisconnected(ownerB); err != nil {
		t.Fatalf("PollerDisconnected(%s): %v", ownerB, err)
	}

	d := poolsExpire(t, p, fc)

	newA, _ := p.Owner("a1")
	newB, _ := p.Owner("b1")
	if newA == ownerA || newA == "pb1" || newA == "pb2" || newA == "" {
		t.Fatalf("Owner(a1) after expiry = %q, want the other type-A poller", newA)
	}
	if newB == ownerB || newB == "pa1" || newB == "pa2" || newB == "" {
		t.Fatalf("Owner(b1) after expiry = %q, want the other type-B poller", newB)
	}
	if !slices.Contains(d[newA].Added, "a1") {
		t.Fatalf("Tick deltas[%s].Added = %v, want a1", newA, d[newA].Added)
	}
	if !slices.Contains(d[newB].Added, "b1") {
		t.Fatalf("Tick deltas[%s].Added = %v, want b1", newB, d[newB].Added)
	}
}
