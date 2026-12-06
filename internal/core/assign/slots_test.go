package assign

// ASSUMPTIONS:
// - PollerConnected(id string), PollerDisconnected(id string) and Tick() take exactly these
//   arguments. They are called as plain statements so their return values (Deltas, and an
//   error where the method has one) do not need to be known here.
// - engineAddN fills the intervals map it is given with every signal id it adds, so the new
//   ids are the keys of a fresh map passed to it.
// - SignalUpdated and SignalRemoved signatures are not stated, so their "move no slot" rule is
//   covered here only through SignalAdded (via engineAddN); engine_test.go covers their deltas.
// - The tie order among equally heavy slots on grace expiry is not stated, so expiry is checked
//   by its outcome (survivors only, weight spread bounded), not by an exact slot-by-slot plan.

import (
	"hash/fnv"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock/clocktest"
)

const slotsSlowInterval = 300 * time.Second

const slotsEpsilon = 1e-9

// slotsRefSlot is an independent FNV-1a 32-bit reference for SlotOf.
func slotsRefSlot(t *testing.T, id string, slots int) int {
	t.Helper()
	h := fnv.New32a()
	if _, err := h.Write([]byte(id)); err != nil {
		t.Fatalf("fnv Write(%q): %v", id, err)
	}
	return int(h.Sum32() % uint32(slots))
}

// slotsAdd adds n signals through engineAddN and returns their ids, sorted, after merging
// them into all.
func slotsAdd(e *Engine, all map[string]time.Duration, prefix string, n int, iv time.Duration) []string {
	fresh := map[string]time.Duration{}
	engineAddN(e, fresh, prefix, n, iv)
	ids := make([]string, 0, len(fresh))
	for id, v := range fresh {
		all[id] = v
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func slotsSortedIDs(all map[string]time.Duration) []string {
	ids := make([]string, 0, len(all))
	for id := range all {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func slotsWeight(iv time.Duration) float64 {
	return 1 / iv.Seconds()
}

func slotsPollerIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = "p" + strconv.Itoa(i+1)
	}
	return ids
}

// slotsOwners returns signal -> poller for every assigned signal in all.
func slotsOwners(e *Engine, all map[string]time.Duration) map[string]string {
	out := map[string]string{}
	for id := range all {
		if p, ok := e.Owner(id); ok {
			out[id] = p
		}
	}
	return out
}

// slotsSlotOwners returns slot -> poller as seen through the assigned signals, failing when
// two signals of one slot have different owners.
func slotsSlotOwners(t *testing.T, e *Engine, all map[string]time.Duration, slots int) map[int]string {
	t.Helper()
	out := map[int]string{}
	for _, id := range slotsSortedIDs(all) {
		p, ok := e.Owner(id)
		if !ok {
			continue
		}
		s := slotsRefSlot(t, id, slots)
		if prev, seen := out[s]; seen && prev != p {
			t.Fatalf("slot %d has two owners: %q and %q (signal %q)", s, prev, p, id)
		}
		out[s] = p
	}
	return out
}

// slotsLoads returns the summed weight of each poller's signals; every poller in pollers
// appears, even with zero load.
func slotsLoads(e *Engine, all map[string]time.Duration, pollers []string) map[string]float64 {
	loads := map[string]float64{}
	for _, p := range pollers {
		loads[p] = 0
	}
	for id, iv := range all {
		if p, ok := e.Owner(id); ok {
			loads[p] += slotsWeight(iv)
		}
	}
	return loads
}

func slotsHeaviest(t *testing.T, all map[string]time.Duration, slots int) float64 {
	t.Helper()
	w := map[int]float64{}
	for id, iv := range all {
		w[slotsRefSlot(t, id, slots)] += slotsWeight(iv)
	}
	heaviest := 0.0
	for _, v := range w {
		if v > heaviest {
			heaviest = v
		}
	}
	return heaviest
}

func slotsSpread(loads map[string]float64) float64 {
	first := true
	lo, hi := 0.0, 0.0
	for _, v := range loads {
		if first {
			lo, hi, first = v, v, false
			continue
		}
		if v < lo {
			lo = v
		}
		if v > hi {
			hi = v
		}
	}
	return hi - lo
}

func TestSlotOfMatchesFNV(t *testing.T) {
	ids := []string{"", "a", "sig-1", "sig-2", "controller/0042", "zzzzzzzzzzzzzzzz"}
	for _, slots := range []int{1, 7, 16, 1024} {
		for _, id := range ids {
			got := SlotOf(id, slots)
			want := slotsRefSlot(t, id, slots)
			if got != want {
				t.Errorf("SlotOf(%q, %d) = %d, want FNV-1a 32-bit mod slots = %d", id, slots, got, want)
			}
			if got < 0 || got >= slots {
				t.Errorf("SlotOf(%q, %d) = %d, out of range [0, %d)", id, slots, got, slots)
			}
		}
	}
}

func TestEngineDefaultSlots(t *testing.T) {
	if DefaultSlots != 1024 {
		t.Fatalf("DefaultSlots = %d, want 1024", DefaultSlots)
	}
	// Two pollers connect before any signal exists, on the default (zero) Slots option.
	e, _ := newEngineForTest(t)
	e.PollerConnected("p1")
	e.PollerConnected("p2")
	all := map[string]time.Duration{}
	slotsAdd(e, all, "d", 8192, engineFastInterval)
	engineCheckInvariants(t, e, []string{"p1", "p2"}, all)

	so := slotsSlotOwners(t, e, all, DefaultSlots)
	counts := map[string]int{}
	for _, p := range so {
		counts[p]++
	}
	for p := range counts {
		if p != "p1" && p != "p2" {
			t.Fatalf("slot owned by unknown poller %q", p)
		}
	}
	// Each poller owns 512 of 1024 slots to within one. Only slots holding a signal are
	// visible, so each visible count must be <= 513 and >= visible-total - 513.
	total := len(so)
	for _, p := range []string{"p1", "p2"} {
		c := counts[p]
		if c > 513 || c < total-513 {
			t.Errorf("poller %s owns %d of %d visible slots, want about 512 of 1024 (within one)", p, c, total)
		}
	}
}

func TestEngineEmptySlotsSplit(t *testing.T) {
	for _, n := range []int{2, 3, 4} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			e := NewEngine(Options{Clock: clocktest.NewFake(), Slots: 16})
			pollers := slotsPollerIDs(n)
			for _, p := range pollers {
				e.PollerConnected(p)
			}
			all := map[string]time.Duration{}
			slotsAdd(e, all, "s", 400, engineFastInterval)
			engineCheckInvariants(t, e, pollers, all)

			so := slotsSlotOwners(t, e, all, 16)
			if len(so) != 16 {
				t.Fatalf("400 signals cover %d of 16 slots, want all 16", len(so))
			}
			counts := map[string]int{}
			for _, p := range pollers {
				counts[p] = 0
			}
			for _, p := range so {
				counts[p]++
			}
			lo, hi := 16, 0
			for _, c := range counts {
				lo = min(lo, c)
				hi = max(hi, c)
			}
			if hi-lo > 1 {
				t.Errorf("pollers connected before signals own %v slots, want counts within one", counts)
			}
		})
	}
}

func TestEngineFirstPollerAll(t *testing.T) {
	e := NewEngine(Options{Clock: clocktest.NewFake(), Slots: 16})
	all := map[string]time.Duration{}
	ids := slotsAdd(e, all, "f", 50, engineFastInterval)
	for _, id := range ids {
		if p, ok := e.Owner(id); ok {
			t.Fatalf("Owner(%q) = %q before any poller, want unassigned", id, p)
		}
	}
	e.PollerConnected("p1")
	for _, id := range ids {
		p, ok := e.Owner(id)
		if !ok || p != "p1" {
			t.Errorf("Owner(%q) = %q, %v; the first poller takes every slot, want p1", id, p, ok)
		}
	}
}

func TestEngineOwnerUnknown(t *testing.T) {
	e, _ := newEngineForTest(t)
	if p, ok := e.Owner("no-such-signal"); ok || p != "" {
		t.Errorf("Owner(unknown) = %q, %v, want \"\", false", p, ok)
	}
	e.PollerConnected("p1")
	if p, ok := e.Owner("no-such-signal"); ok || p != "" {
		t.Errorf("Owner(unknown) with a poller = %q, %v, want \"\", false", p, ok)
	}
}

func TestEngineAddMovesNoSlot(t *testing.T) {
	e := NewEngine(Options{Clock: clocktest.NewFake(), Slots: 16})
	all := map[string]time.Duration{}
	e.PollerConnected("p1")
	slotsAdd(e, all, "a", 200, engineFastInterval)
	e.PollerConnected("p2")
	slotsAdd(e, all, "b", 200, slotsSlowInterval)

	so := slotsSlotOwners(t, e, all, 16)
	if len(so) != 16 {
		t.Fatalf("400 signals cover %d of 16 slots, want all 16", len(so))
	}
	before := slotsOwners(e, all)

	// A heavy burst of fast signals must not move any slot.
	added := slotsAdd(e, all, "c", 300, 10*time.Second)
	for id, p := range before {
		if got, ok := e.Owner(id); !ok || got != p {
			t.Errorf("signal %q moved from %q to %q (ok=%v) on SignalAdded, want no move", id, p, got, ok)
		}
	}
	for _, id := range added {
		want := so[slotsRefSlot(t, id, 16)]
		if got, ok := e.Owner(id); !ok || got != want {
			t.Errorf("added signal %q owned by %q (ok=%v), want its slot's owner %q", id, got, ok, want)
		}
	}
	engineCheckInvariants(t, e, []string{"p1", "p2"}, all)
	slotsSlotOwners(t, e, all, 16)
}

func TestEngineWeightBalance(t *testing.T) {
	cases := []struct {
		name  string
		early int // pollers connected before signals are added
		total int
	}{
		{"all-after", 0, 3},
		{"one-before", 1, 3},
		{"two-before", 2, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := NewEngine(Options{Clock: clocktest.NewFake(), Slots: 64})
			pollers := slotsPollerIDs(tc.total)
			for _, p := range pollers[:tc.early] {
				e.PollerConnected(p)
			}
			all := map[string]time.Duration{}
			slotsAdd(e, all, "fast", 300, engineFastInterval)
			slotsAdd(e, all, "slow", 300, slotsSlowInterval)
			slotsAdd(e, all, "hot", 60, 30*time.Second)
			for _, p := range pollers[tc.early:] {
				e.PollerConnected(p)
			}
			engineCheckInvariants(t, e, pollers, all)
			slotsSlotOwners(t, e, all, 64)

			if tc.early == 0 {
				// The connects all followed the signals, so the weight step balanced them.
				loads := slotsLoads(e, all, pollers)
				spread := slotsSpread(loads)
				heaviest := slotsHeaviest(t, all, 64)
				if spread > heaviest+slotsEpsilon {
					t.Errorf("weight spread %.6f exceeds heaviest slot %.6f; loads %v", spread, heaviest, loads)
				}
			}
			for _, p := range pollers {
				if len(e.Assignment(p)) == 0 {
					t.Errorf("poller %s holds no signals after connects", p)
				}
			}
		})
	}
}

func TestEngineConnectsBalance(t *testing.T) {
	e := NewEngine(Options{Clock: clocktest.NewFake(), Slots: 64})
	all := map[string]time.Duration{}
	slotsAdd(e, all, "fast", 400, engineFastInterval)
	slotsAdd(e, all, "slow", 400, slotsSlowInterval)
	pollers := slotsPollerIDs(5)
	heaviest := slotsHeaviest(t, all, 64)
	for i, p := range pollers {
		e.PollerConnected(p)
		loads := slotsLoads(e, all, pollers[:i+1])
		if spread := slotsSpread(loads); spread > heaviest+slotsEpsilon {
			t.Errorf("after connecting %s: weight spread %.6f exceeds heaviest slot %.6f; loads %v", p, spread, heaviest, loads)
		}
	}
	engineCheckInvariants(t, e, pollers, all)
}

func TestEngineReconnectKeeps(t *testing.T) {
	clk := clocktest.NewFake()
	e := NewEngine(Options{Clock: clk, Slots: 32})
	all := map[string]time.Duration{}
	slotsAdd(e, all, "r", 300, engineFastInterval)
	for _, p := range []string{"p1", "p2", "p3"} {
		e.PollerConnected(p)
	}
	before := slotsOwners(e, all)

	if _, err := e.PollerDisconnected("p2"); err != nil {
		t.Fatalf("PollerDisconnected(%q): %v", "p2", err)
	}
	clk.Advance(DefaultGracePeriod / 2)
	e.Tick()
	for id, p := range before {
		if got, ok := e.Owner(id); !ok || got != p {
			t.Errorf("in grace: signal %q owned by %q (ok=%v), want %q (a grace poller keeps its slots)", id, got, ok, p)
		}
	}

	e.PollerConnected("p2")
	clk.Advance(2 * DefaultGracePeriod)
	e.Tick()
	for id, p := range before {
		if got, ok := e.Owner(id); !ok || got != p {
			t.Errorf("after reconnect in grace: signal %q owned by %q (ok=%v), want %q", id, got, ok, p)
		}
	}
}

func TestEngineGraceSpreads(t *testing.T) {
	clk := clocktest.NewFake()
	e := NewEngine(Options{Clock: clk, Slots: 32})
	all := map[string]time.Duration{}
	slotsAdd(e, all, "fast", 300, engineFastInterval)
	slotsAdd(e, all, "slow", 300, slotsSlowInterval)
	for _, p := range []string{"p1", "p2", "p3"} {
		e.PollerConnected(p)
	}
	before := slotsOwners(e, all)
	if len(e.Assignment("p3")) == 0 {
		t.Fatal("p3 holds no signals before expiry; test needs it to hold some")
	}

	if _, err := e.PollerDisconnected("p3"); err != nil {
		t.Fatalf("PollerDisconnected(%q): %v", "p3", err)
	}
	clk.Advance(DefaultGracePeriod + time.Second)
	e.Tick()

	for id, p := range before {
		got, ok := e.Owner(id)
		if !ok {
			t.Errorf("signal %q unassigned after p3 expired, want a surviving owner", id)
			continue
		}
		if got == "p3" {
			t.Errorf("signal %q still owned by expired p3", id)
		}
		if p != "p3" && got != p {
			t.Errorf("signal %q moved from survivor %q to %q on expiry, want only p3's slots to move", id, p, got)
		}
	}
	if n := len(e.Assignment("p3")); n != 0 {
		t.Errorf("expired p3 still holds %d signals", n)
	}
	engineCheckInvariants(t, e, []string{"p1", "p2"}, all)
	slotsSlotOwners(t, e, all, 32)

	loads := slotsLoads(e, all, []string{"p1", "p2"})
	heaviest := slotsHeaviest(t, all, 32)
	if spread := slotsSpread(loads); spread > heaviest+slotsEpsilon {
		t.Errorf("after expiry weight spread %.6f exceeds heaviest slot %.6f; loads %v", spread, heaviest, loads)
	}
}

func TestEngineLastExpiryUnowned(t *testing.T) {
	clk := clocktest.NewFake()
	e := NewEngine(Options{Clock: clk, Slots: 16})
	all := map[string]time.Duration{}
	e.PollerConnected("p1")
	slotsAdd(e, all, "x", 100, engineFastInterval)

	if _, err := e.PollerDisconnected("p1"); err != nil {
		t.Fatalf("PollerDisconnected(%q): %v", "p1", err)
	}
	clk.Advance(DefaultGracePeriod + time.Second)
	e.Tick()
	for id := range all {
		if p, ok := e.Owner(id); ok {
			t.Errorf("signal %q owned by %q after the last poller expired, want unassigned", id, p)
		}
	}

	late := slotsAdd(e, all, "y", 20, engineFastInterval)
	for _, id := range late {
		if p, ok := e.Owner(id); ok {
			t.Errorf("signal %q added with no poller owned by %q, want unassigned", id, p)
		}
	}

	e.PollerConnected("p2")
	for id := range all {
		if p, ok := e.Owner(id); !ok || p != "p2" {
			t.Errorf("signal %q owned by %q (ok=%v) after p2 connected alone, want p2", id, p, ok)
		}
	}
}

func TestEngineSameSequence(t *testing.T) {
	run := func() map[string]string {
		clk := clocktest.NewFake()
		e := NewEngine(Options{Clock: clk, Slots: 64})
		all := map[string]time.Duration{}
		e.PollerConnected("p2")
		slotsAdd(e, all, "a", 200, engineFastInterval)
		e.PollerConnected("p1")
		slotsAdd(e, all, "b", 200, slotsSlowInterval)
		e.PollerConnected("p3")
		if _, err := e.PollerDisconnected("p2"); err != nil {
			t.Fatalf("PollerDisconnected(%q): %v", "p2", err)
		}
		clk.Advance(DefaultGracePeriod + time.Second)
		e.Tick()
		e.PollerConnected("p4")
		slotsAdd(e, all, "c", 100, 30*time.Second)
		return slotsOwners(e, all)
	}
	first := run()
	second := run()
	if len(first) != len(second) {
		t.Fatalf("runs assigned %d and %d signals, want identical", len(first), len(second))
	}
	for id, p := range first {
		if second[id] != p {
			t.Errorf("signal %q owned by %q in one run and %q in another, want deterministic", id, p, second[id])
		}
	}
}
