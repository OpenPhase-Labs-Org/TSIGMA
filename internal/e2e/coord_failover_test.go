package e2e

// ASSUMPTIONS:
// - e2eToken -> e2ePollerID is a valid token -> poller id pair; a second pair written inline here is accepted the same way.
// - With 10 signals and two pollers, hashing gives the second poller some but not all of them; the exact split is not asserted.
// - A moved signal stops being collected by its old poller within about one interval after the move.
// - With a 1s grace period, the dropped poller's signals are not collected by the other poller in the first 500ms after it stops.
// - While the core is stopped, its store is still readable through App.Store() and no mark is applied to it.
// - After a core restart the poller reconnects within the default 30s grace period and keeps ownership, so the mark it holds
//   (the latest collect, at least the one counted just before Restart) is stored.

import (
	"fmt"
	"testing"
	"time"

	coreapp "github.com/OpenPhase-Labs-Org/tsigma/internal/core/app"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

// Second poller identity for the two-poller tests (test data).
const (
	e2eSecondToken    = "e2e-token-2"
	e2eSecondPollerID = "poller-2"
)

// upsertSignalsEvery stores n pollable signals named prefix-NNNN with the given poll interval and returns their ids.
func upsertSignalsEvery(t *testing.T, core *coreHandle, prefix string, n, seconds int) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s-%04d", prefix, i)
		sig := pollableSignal(id)
		sig.Metadata["collection"].(map[string]any)["poll_interval_seconds"] = seconds
		upsertSignal(t, core, sig)
		ids = append(ids, id)
	}
	return ids
}

// collectedBy returns the ids among ids that s has collected at least once.
func collectedBy(s *stubCollector, ids []string) []string {
	var got []string
	for _, id := range ids {
		if s.Calls(id) > 0 {
			got = append(got, id)
		}
	}
	return got
}

func twoPollerTokens() map[string]string {
	return map[string]string{e2eToken: e2ePollerID, e2eSecondToken: e2eSecondPollerID}
}

func TestE2ESecondPollerShare(t *testing.T) {
	core := startCore(t, twoPollerTokens())
	ids := upsertSignalsEvery(t, core, "bal", 10, 1)

	first := newStubCollector(0)
	startPoller(t, core.Addr, e2eToken, first)
	waitFor(t, "first poller collects every signal", func() bool {
		return len(collectedBy(first, ids)) == len(ids)
	})

	second := newStubCollector(0)
	startPoller(t, core.Addr, e2eSecondToken, second)
	waitFor(t, "second poller takes its share", func() bool {
		return len(collectedBy(second, ids)) > 0
	})

	// Let any further moves show before judging the share.
	time.Sleep(1500 * time.Millisecond)
	moved := collectedBy(second, ids)
	if len(moved) == len(ids) {
		t.Fatalf("second poller took all %d signals, want a share", len(ids))
	}
	isMoved := map[string]bool{}
	for _, id := range moved {
		isMoved[id] = true
	}

	before := map[string]int{}
	for _, id := range ids {
		before[id] = first.Calls(id)
	}
	time.Sleep(2500 * time.Millisecond)
	for _, id := range ids {
		after := first.Calls(id)
		if isMoved[id] && after != before[id] {
			t.Errorf("first poller still collects moved signal %s (%d -> %d calls)", id, before[id], after)
		}
		if !isMoved[id] && after <= before[id] {
			t.Errorf("first poller stopped collecting kept signal %s (%d calls)", id, after)
		}
	}
}

func TestE2EFailover(t *testing.T) {
	const grace = time.Second
	core := startCore(t, twoPollerTokens(), func(c *coreapp.Config) { c.GracePeriod = grace })
	ids := upsertSignalsEvery(t, core, "fail", 10, 1)

	first := newStubCollector(0)
	startPoller(t, core.Addr, e2eToken, first)
	waitFor(t, "first poller collects every signal", func() bool {
		return len(collectedBy(first, ids)) == len(ids)
	})

	second := newStubCollector(0)
	stopSecond := startPoller(t, core.Addr, e2eSecondToken, second)
	waitFor(t, "second poller takes its share", func() bool {
		return len(collectedBy(second, ids)) > 0
	})
	time.Sleep(1500 * time.Millisecond)
	held := collectedBy(second, ids)
	if len(held) == 0 {
		t.Fatal("second poller holds no signals before it is stopped")
	}

	stopSecond()
	secondTotal := second.Total()
	snap := map[string]int{}
	for _, id := range held {
		snap[id] = first.Calls(id)
	}

	// Not before the grace period.
	time.Sleep(grace / 2)
	for _, id := range held {
		if got := first.Calls(id); got != snap[id] {
			t.Errorf("signal %s taken over before the grace period (%d -> %d calls)", id, snap[id], got)
		}
	}

	waitFor(t, "first poller takes over the stopped poller's signals", func() bool {
		for _, id := range held {
			if first.Calls(id) <= snap[id] {
				return false
			}
		}
		return true
	})
	for _, id := range held {
		if _, ok := core.App.Store().Checkpoints().Get(id, signals.MethodHTTPPull); !ok {
			t.Errorf("no stored mark for taken-over signal %s", id)
		}
	}
	if got := second.Total(); got != secondTotal {
		t.Errorf("stopped poller kept collecting: total %d -> %d", secondTotal, got)
	}
}

func TestE2ECoreRestart(t *testing.T) {
	core := startCore(t, e2eTokens())
	ids := upsertSignalsEvery(t, core, "restart", 1, 1)
	id := ids[0]

	stub := newStubCollector(0)
	startPoller(t, core.Addr, e2eToken, stub)
	waitForStoredMark(t, core, id)

	core.Stop()
	nStop := stub.Calls(id)
	storedAtStop, _ := core.App.Store().Checkpoints().Get(id, signals.MethodHTTPPull)

	waitFor(t, "poller keeps collecting while the core is down", func() bool {
		return stub.Calls(id) >= nStop+2
	})
	nHeld := stub.Calls(id)
	if got, _ := core.App.Store().Checkpoints().Get(id, signals.MethodHTTPPull); got.LastFilename != storedAtStop.LastFilename {
		t.Fatalf("stored mark changed while the core was down: %q -> %q", storedAtStop.LastFilename, got.LastFilename)
	}

	core.Restart(t)
	waitFor(t, "mark held while the core was down is stored after reconnect", func() bool {
		m, ok := core.App.Store().Checkpoints().Get(id, signals.MethodHTTPPull)
		if !ok {
			return false
		}
		for k := nHeld; k <= stub.Calls(id); k++ {
			if m.LastFilename == stubFilename(id, k) {
				return true
			}
		}
		return false
	})
}
