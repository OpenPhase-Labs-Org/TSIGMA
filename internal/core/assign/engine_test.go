// ASSUMPTIONS:
// - Package assign exports Options{Clock clock.Clock; GracePeriod time.Duration}; nil Clock -> clock.Real(), zero GracePeriod -> DefaultGracePeriod.
// - DefaultGracePeriod = 30 * time.Second (decision 5).
// - func NewEngine(opts Options) *Engine.
// - type Delta struct{ Added, Updated, Removed []string } holds signal ids, sorted; nil and empty are equivalent.
// - type Deltas map[string]Delta keyed by poller id; pollers with no change are omitted.
// - (*Engine).PollerConnected(id string) Deltas.
// - (*Engine).PollerDisconnected(id string) (Deltas, error); unknown poller -> errors.Is(err, ErrUnknownPoller).
// - (*Engine).SignalAdded(id string, interval time.Duration) Deltas.
// - (*Engine).SignalUpdated(id string, interval time.Duration) (Deltas, error); unknown signal -> errors.Is(err, ErrUnknownSignal).
// - (*Engine).SignalRemoved(id string) (Deltas, error); unknown signal -> errors.Is(err, ErrUnknownSignal). A signal that is no longer pollable is fed in as SignalRemoved.
// - (*Engine).Tick() Deltas expires grace periods by comparing Options.Clock.Now() against each deadline; a grace period expires when now >= disconnect time + GracePeriod.
// - (*Engine).Assignment(pollerID string) []string returns the sorted signal ids held by that poller, including a disconnected poller still within its grace period; nil/empty for an unknown or expired poller.
// - (*Engine).Unassigned() []string returns the sorted ids of signals held with no poller.
// - A moved signal appears in the source poller's Removed and the destination poller's Added.
// - signals.DefaultPollInterval is a time.Duration (300 * time.Second).
// - Disconnecting a poller produces no deltas for connected pollers; reconnecting within the grace period moves nothing.
package assign

import (
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock/clocktest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

const engineFastInterval = 60 * time.Second

func newEngineForTest(t *testing.T) (*Engine, *clocktest.Fake) {
	t.Helper()
	fc := clocktest.NewFake()
	return NewEngine(Options{Clock: fc}), fc
}

func engineNorm(ids []string) []string {
	out := append([]string{}, ids...)
	sort.Strings(out)
	return out
}

func engineSameIDs(a, b []string) bool {
	x, y := engineNorm(a), engineNorm(b)
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// engineCheckInvariants asserts every signal in intervals is held by exactly
// one of pollers.
func engineCheckInvariants(t *testing.T, e *Engine, pollers []string, intervals map[string]time.Duration) {
	t.Helper()
	owner := map[string]string{}
	for _, p := range pollers {
		for _, s := range e.Assignment(p) {
			if prev, ok := owner[s]; ok {
				t.Fatalf("signal %s assigned to both %s and %s", s, prev, p)
			}
			owner[s] = p
			if _, ok := intervals[s]; !ok {
				t.Fatalf("poller %s holds unexpected signal %s", p, s)
			}
		}
	}
	for s := range intervals {
		if _, ok := owner[s]; !ok {
			t.Fatalf("signal %s not assigned to any of %v", s, pollers)
		}
	}
}

func engineAddN(e *Engine, intervals map[string]time.Duration, prefix string, n int, iv time.Duration) {
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("%s%d", prefix, i)
		intervals[id] = iv
		e.SignalAdded(id, iv)
	}
}

func TestEngineDefaultGrace(t *testing.T) {
	if DefaultGracePeriod != 30*time.Second {
		t.Fatalf("DefaultGracePeriod = %v, want 30s", DefaultGracePeriod)
	}
}

func TestEngineOneOwner(t *testing.T) {
	e, _ := newEngineForTest(t)
	e.PollerConnected("p1")
	e.PollerConnected("p2")
	e.PollerConnected("p3")
	intervals := map[string]time.Duration{}
	engineAddN(e, intervals, "s", 10, signals.DefaultPollInterval)
	engineCheckInvariants(t, e, []string{"p1", "p2", "p3"}, intervals)
	if u := e.Unassigned(); len(u) != 0 {
		t.Fatalf("Unassigned = %v, want none", u)
	}
}

func TestEngineReconnectInGrace(t *testing.T) {
	e, fc := newEngineForTest(t)
	e.PollerConnected("p1")
	e.PollerConnected("p2")
	intervals := map[string]time.Duration{}
	engineAddN(e, intervals, "s", 20, signals.DefaultPollInterval)
	held := e.Assignment("p2")
	if len(held) == 0 {
		t.Fatal("p2 holds no signals before disconnect")
	}

	d, err := e.PollerDisconnected("p2")
	if err != nil {
		t.Fatalf("PollerDisconnected: %v", err)
	}
	if pd, ok := d["p1"]; ok && len(pd.Added) != 0 {
		t.Fatalf("p1 gained %v on disconnect, want nothing during grace", pd.Added)
	}
	if got := e.Assignment("p2"); !engineSameIDs(got, held) {
		t.Fatalf("p2 during grace = %v, want %v", got, held)
	}

	fc.Advance(DefaultGracePeriod - time.Second)
	if d := e.Tick(); len(d) != 0 {
		t.Fatalf("Tick within grace = %+v, want no deltas", d)
	}

	d = e.PollerConnected("p2")
	if pd, ok := d["p1"]; ok && (len(pd.Added)+len(pd.Removed)) != 0 {
		t.Fatalf("p1 changed on reconnect: %+v", pd)
	}
	if len(d["p2"].Removed) != 0 {
		t.Fatalf("p2 lost %v on reconnect", d["p2"].Removed)
	}
	if got := e.Assignment("p2"); !engineSameIDs(got, held) {
		t.Fatalf("p2 after reconnect = %v, want %v", got, held)
	}

	// The cancelled grace period must not fire later.
	fc.Advance(time.Minute)
	if d := e.Tick(); len(d) != 0 {
		t.Fatalf("Tick after reconnect = %+v, want no deltas", d)
	}
	engineCheckInvariants(t, e, []string{"p1", "p2"}, intervals)
}

func TestEngineGraceDeadline(t *testing.T) {
	e, fc := newEngineForTest(t)
	e.PollerConnected("p1")
	e.PollerConnected("p2")
	intervals := map[string]time.Duration{}
	engineAddN(e, intervals, "s", 20, signals.DefaultPollInterval)
	held := e.Assignment("p2")
	if len(held) == 0 {
		t.Fatal("p2 holds no signals before disconnect")
	}
	if _, err := e.PollerDisconnected("p2"); err != nil {
		t.Fatalf("PollerDisconnected: %v", err)
	}

	fc.Advance(DefaultGracePeriod - time.Nanosecond)
	if d := e.Tick(); len(d) != 0 {
		t.Fatalf("Tick 1ns before deadline = %+v, want none", d)
	}
	fc.Advance(time.Nanosecond)
	d := e.Tick()
	if !engineSameIDs(d["p1"].Added, held) {
		t.Fatalf("p1 Added at deadline = %v, want %v", d["p1"].Added, held)
	}
	if got := e.Assignment("p2"); len(got) != 0 {
		t.Fatalf("expired p2 still holds %v", got)
	}
	engineCheckInvariants(t, e, []string{"p1"}, intervals)
}

func TestEngineGraceOption(t *testing.T) {
	fc := clocktest.NewFake()
	e := NewEngine(Options{Clock: fc, GracePeriod: 5 * time.Second})
	e.PollerConnected("p1")
	e.PollerConnected("p2")
	engineAddN(e, map[string]time.Duration{}, "s", 20, signals.DefaultPollInterval)
	held := e.Assignment("p2")
	if len(held) == 0 {
		t.Fatal("p2 holds no signals before disconnect")
	}
	if _, err := e.PollerDisconnected("p2"); err != nil {
		t.Fatalf("PollerDisconnected: %v", err)
	}
	fc.Advance(5 * time.Second)
	d := e.Tick()
	if !engineSameIDs(d["p1"].Added, held) {
		t.Fatalf("p1 Added = %v, want %v", d["p1"].Added, held)
	}
}

func TestEngineNoPollerUnassigned(t *testing.T) {
	e, _ := newEngineForTest(t)
	if d := e.SignalAdded("s1", signals.DefaultPollInterval); len(d) != 0 {
		t.Fatalf("SignalAdded with no poller = %+v, want no deltas", d)
	}
	e.SignalAdded("s2", engineFastInterval)
	if got := e.Unassigned(); !engineSameIDs(got, []string{"s1", "s2"}) {
		t.Fatalf("Unassigned = %v, want [s1 s2]", got)
	}

	d := e.PollerConnected("p1")
	if !engineSameIDs(d["p1"].Added, []string{"s1", "s2"}) {
		t.Fatalf("p1 Added = %v, want [s1 s2]", d["p1"].Added)
	}
	if got := e.Unassigned(); len(got) != 0 {
		t.Fatalf("Unassigned after connect = %v, want none", got)
	}
}

func TestEngineLastPollerExpires(t *testing.T) {
	e, fc := newEngineForTest(t)
	e.PollerConnected("p1")
	e.SignalAdded("s1", signals.DefaultPollInterval)
	if _, err := e.PollerDisconnected("p1"); err != nil {
		t.Fatalf("PollerDisconnected: %v", err)
	}
	fc.Advance(DefaultGracePeriod)
	e.Tick()
	if got := e.Unassigned(); !engineSameIDs(got, []string{"s1"}) {
		t.Fatalf("Unassigned = %v, want [s1]", got)
	}
	d := e.PollerConnected("p2")
	if !engineSameIDs(d["p2"].Added, []string{"s1"}) {
		t.Fatalf("p2 Added = %v, want [s1]", d["p2"].Added)
	}
}

func TestEngineUpdateStaysWithOwner(t *testing.T) {
	e, _ := newEngineForTest(t)
	e.PollerConnected("p1")
	e.PollerConnected("p2")
	e.SignalAdded("s1", signals.DefaultPollInterval)
	e.SignalAdded("s2", signals.DefaultPollInterval)

	owner := "p1"
	for _, id := range e.Assignment("p2") {
		if id == "s2" {
			owner = "p2"
		}
	}
	d, err := e.SignalUpdated("s2", signals.DefaultPollInterval)
	if err != nil {
		t.Fatalf("SignalUpdated: %v", err)
	}
	if len(d) != 1 {
		t.Fatalf("deltas = %+v, want only %s", d, owner)
	}
	pd := d[owner]
	if !engineSameIDs(pd.Updated, []string{"s2"}) || len(pd.Added) != 0 || len(pd.Removed) != 0 {
		t.Fatalf("%s delta = %+v, want Updated [s2] only", owner, pd)
	}
}

func TestEngineRemoveDelta(t *testing.T) {
	e, _ := newEngineForTest(t)
	e.PollerConnected("p1")
	e.PollerConnected("p2")
	e.SignalAdded("s1", signals.DefaultPollInterval)
	e.SignalAdded("s2", signals.DefaultPollInterval)
	owner := "p1"
	for _, id := range e.Assignment("p2") {
		if id == "s1" {
			owner = "p2"
		}
	}

	d, err := e.SignalRemoved("s1")
	if err != nil {
		t.Fatalf("SignalRemoved: %v", err)
	}
	if len(d) != 1 || !engineSameIDs(d[owner].Removed, []string{"s1"}) {
		t.Fatalf("deltas = %+v, want %s Removed [s1] only", d, owner)
	}
	for _, p := range []string{"p1", "p2"} {
		for _, s := range e.Assignment(p) {
			if s == "s1" {
				t.Fatalf("removed s1 still assigned to %s", p)
			}
		}
	}
}

func TestEngineUnknownErrors(t *testing.T) {
	e, _ := newEngineForTest(t)
	if _, err := e.PollerDisconnected("nope"); !errors.Is(err, ErrUnknownPoller) {
		t.Fatalf("PollerDisconnected unknown err = %v, want ErrUnknownPoller", err)
	}
	if _, err := e.SignalUpdated("nope", signals.DefaultPollInterval); !errors.Is(err, ErrUnknownSignal) {
		t.Fatalf("SignalUpdated unknown err = %v, want ErrUnknownSignal", err)
	}
	if _, err := e.SignalRemoved("nope"); !errors.Is(err, ErrUnknownSignal) {
		t.Fatalf("SignalRemoved unknown err = %v, want ErrUnknownSignal", err)
	}
}

func TestFakeClockAdvance(t *testing.T) {
	fc := clocktest.NewFake()
	if !fc.Now().Equal(clocktest.Epoch) {
		t.Fatalf("Now = %v, want %v", fc.Now(), clocktest.Epoch)
	}
	if !fc.Now().Equal(clocktest.Epoch) {
		t.Fatalf("Now moved without Advance: %v", fc.Now())
	}
	fc.Advance(3 * time.Second)
	if want := clocktest.Epoch.Add(3 * time.Second); !fc.Now().Equal(want) {
		t.Fatalf("Now = %v, want %v", fc.Now(), want)
	}
}

func TestFakeClockTimerDeadline(t *testing.T) {
	fc := clocktest.NewFake()
	tm := fc.NewTimer(5 * time.Second)
	fc.Advance(5*time.Second - time.Nanosecond)
	select {
	case v := <-tm.C():
		t.Fatalf("timer fired early at %v", v)
	default:
	}
	fc.Advance(time.Nanosecond)
	select {
	case v := <-tm.C():
		if want := clocktest.Epoch.Add(5 * time.Second); !v.Equal(want) {
			t.Fatalf("fired with %v, want %v", v, want)
		}
	default:
		t.Fatal("timer did not fire at its deadline")
	}
	if tm.Stop() {
		t.Fatal("Stop after firing = true, want false")
	}
}

func TestFakeClockTimerStop(t *testing.T) {
	fc := clocktest.NewFake()
	tm := fc.NewTimer(time.Second)
	if fc.PendingTimers() != 1 {
		t.Fatalf("PendingTimers = %d, want 1", fc.PendingTimers())
	}
	if !tm.Stop() {
		t.Fatal("Stop on pending timer = false, want true")
	}
	if fc.PendingTimers() != 0 {
		t.Fatalf("PendingTimers after Stop = %d, want 0", fc.PendingTimers())
	}
	fc.Advance(time.Minute)
	select {
	case v := <-tm.C():
		t.Fatalf("stopped timer fired at %v", v)
	default:
	}
}
