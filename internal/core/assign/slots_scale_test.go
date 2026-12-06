// ASSUMPTIONS:
// - newEngineForTest(t) builds an Engine with the default slot count (DefaultSlots).
// - Deltas is keyed by poller id; a connect reports moved signals as Removed from the
//   giving poller and Added to the connecting poller.
// - A 300 s interval is written as a local constant rather than signals.DefaultPollInterval
//   so this file does not depend on that constant's exact type.
// - Signal ids are "scale-sig-<i>" and poller ids "p1".."p4"; built locally so no helper
//   signature from another test file is assumed.
// - The bounds are generous on purpose: they catch quadratic cost, not tuning.

package assign

import (
	"fmt"
	"testing"
	"time"
)

const scaleSlowInterval = 300 * time.Second

// scaleSignalIDs returns n distinct signal ids.
func scaleSignalIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("scale-sig-%d", i)
	}
	return ids
}

// scaleInterval alternates 60 s and 300 s intervals.
func scaleInterval(i int) time.Duration {
	if i%2 == 0 {
		return engineFastInterval
	}
	return scaleSlowInterval
}

// scaleEngine returns an engine with three pollers connected and n signals added
// (untimed setup).
func scaleEngine(t *testing.T, n int) (*Engine, []string) {
	t.Helper()
	e, _ := newEngineForTest(t)
	for _, p := range []string{"p1", "p2", "p3"} {
		e.PollerConnected(p)
	}
	ids := scaleSignalIDs(n)
	for i, id := range ids {
		e.SignalAdded(id, scaleInterval(i))
	}
	return e, ids
}

// TestEngineAddScale: with 3 pollers connected, adding 20,000 signals takes under
// 2 s and 100,000 under 10 s.
func TestEngineAddScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test skipped under -short")
	}
	cases := []struct {
		name  string
		n     int
		bound time.Duration
	}{
		{name: "20k", n: 20000, bound: 2 * time.Second},
		{name: "100k", n: 100000, bound: 10 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := newEngineForTest(t)
			for _, p := range []string{"p1", "p2", "p3"} {
				e.PollerConnected(p)
			}
			ids := scaleSignalIDs(tc.n)

			start := time.Now()
			for i, id := range ids {
				e.SignalAdded(id, scaleInterval(i))
			}
			el := time.Since(start)

			if el > tc.bound {
				t.Fatalf("%d SignalAdded calls with 3 pollers took %v, want under %v (quadratic cost?)", tc.n, el, tc.bound)
			}
			for _, id := range ids {
				if _, ok := e.Owner(id); !ok {
					t.Fatalf("signal %q has no owner after SignalAdded with 3 pollers connected", id)
				}
			}
		})
	}
}

// TestEngineOwnerScale: 100,000 Owner calls on a 100,000-signal engine take under 1 s.
func TestEngineOwnerScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test skipped under -short")
	}
	const n = 100000
	const bound = 1 * time.Second
	e, ids := scaleEngine(t, n)

	owners := make([]string, n)
	oks := make([]bool, n)
	start := time.Now()
	for i, id := range ids {
		owners[i], oks[i] = e.Owner(id)
	}
	el := time.Since(start)

	if el > bound {
		t.Fatalf("%d Owner calls on a %d-signal engine took %v, want under %v", n, n, el, bound)
	}
	for i, id := range ids {
		if !oks[i] || owners[i] == "" {
			t.Fatalf("Owner(%q) = (%q, %v), want an owner among p1..p3", id, owners[i], oks[i])
		}
	}
}

// TestEngineFourthConnectScale: a fourth poller connecting to a 100,000-signal engine
// takes under 2 s and moves only the signals of the slots it takes.
func TestEngineFourthConnectScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test skipped under -short")
	}
	const n = 100000
	const bound = 2 * time.Second
	e, ids := scaleEngine(t, n)

	before := make(map[string]string, n)
	for _, id := range ids {
		o, ok := e.Owner(id)
		if !ok {
			t.Fatalf("signal %q has no owner before the fourth connect", id)
		}
		before[id] = o
	}

	start := time.Now()
	d := e.PollerConnected("p4")
	el := time.Since(start)

	if el > bound {
		t.Fatalf("fourth PollerConnected on a %d-signal engine took %v, want under %v", n, el, bound)
	}

	moved := 0
	slotMoved := make(map[int]bool)
	slotStayed := make(map[int]bool)
	for _, id := range ids {
		after, ok := e.Owner(id)
		if !ok {
			t.Fatalf("signal %q lost its owner on the fourth connect", id)
		}
		s := SlotOf(id, DefaultSlots)
		if after == before[id] {
			slotStayed[s] = true
			continue
		}
		if after != "p4" {
			t.Fatalf("signal %q moved %q -> %q on p4's connect; a connect may only move signals to p4", id, before[id], after)
		}
		moved++
		slotMoved[s] = true
	}
	if moved == 0 {
		t.Fatalf("fourth poller took no signals from a %d-signal engine", n)
	}
	for s := range slotMoved {
		if slotStayed[s] {
			t.Fatalf("slot %d was split by the connect: some of its signals moved to p4 and some stayed", s)
		}
	}

	if got := len(d["p4"].Added); got != moved {
		t.Fatalf("connect delta Added for p4 has %d signals, want %d (the signals that moved)", got, moved)
	}
	removed := 0
	for p, delta := range d {
		if p == "p4" {
			continue
		}
		if len(delta.Added) != 0 {
			t.Fatalf("connect delta adds %d signals to %q, want only p4 to gain signals", len(delta.Added), p)
		}
		removed += len(delta.Removed)
	}
	if removed != moved {
		t.Fatalf("connect delta removes %d signals from p1..p3, want %d (the signals that moved)", removed, moved)
	}
}
