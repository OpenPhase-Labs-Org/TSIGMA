package e2e

// ASSUMPTIONS:
// - Module path is github.com/OpenPhase-Labs-Org/tsigma; the packages used are
//   internal/core/signals, internal/poller/client and gen/tsigma/coord/v1.
// - client.DefaultWorkers is an exported integer constant (500) and is the worker
//   count startPoller's poller runs with.
// - pollableSignal(id) sets the signal's id to id, so the assignment's signal_id
//   equals the id passed in.
// - timeout_seconds and poll_interval_seconds are integers in the collection block.
// - Latency classes and per-signal latency come from FNV-1a 32 (hash/fnv) of the
//   signal id, so every run sees the same model.
// - The dead-signal LastError comes from context.DeadlineExceeded ("context
//   deadline exceeded"), so it contains "deadline".

import (
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	coordv1 "github.com/OpenPhase-Labs-Org/tsigma/gen/tsigma/coord/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/client"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// scaleClass is the latency class a signal falls in under decision 16's model.
type scaleClass int

const (
	scaleHealthy  scaleClass = iota // 85%: 200 ms - 1 s at factor 1
	scaleCellular                   // 5%: 3 s - 5 s at factor 1
	scaleDead                       // 10%: blocks until the poll deadline
)

// scaleHash is FNV-1a 32 of s, from the standard library.
func scaleHash(s string) uint32 {
	h := fnv.New32a()
	if _, err := h.Write([]byte(s)); err != nil {
		panic(fmt.Sprintf("fnv write: %v", err))
	}
	return h.Sum32()
}

// scaleClassOf buckets a signal id into 0-99: 0-84 healthy, 85-89 cellular,
// 90-99 dead.
func scaleClassOf(id string) scaleClass {
	switch b := scaleHash(id) % 100; {
	case b < 85:
		return scaleHealthy
	case b < 90:
		return scaleCellular
	default:
		return scaleDead
	}
}

// scaleCollector gives each signal a deterministic latency from a hash of its
// id, divided by factor, and counts calls and peak in-flight collects.
type scaleCollector struct {
	factor int

	mu       sync.Mutex
	calls    map[string]int
	inFlight int
	peak     int
}

func newScaleCollector(factor int) *scaleCollector {
	return &scaleCollector{factor: factor, calls: make(map[string]int)}
}

// latency returns the signal's simulated poll latency at factor 1.
func (s *scaleCollector) latency(id string, class scaleClass) time.Duration {
	h := scaleHash(id + "/latency")
	switch class {
	case scaleCellular:
		return 3*time.Second + time.Duration(h%2001)*time.Millisecond
	default:
		return 200*time.Millisecond + time.Duration(h%801)*time.Millisecond
	}
}

func (s *scaleCollector) Collect(ctx context.Context, a *coordv1.ControllerAssignment) (*coordv1.HighWaterMark, error) {
	id := a.GetSignalId()
	s.mu.Lock()
	s.calls[id]++
	s.inFlight++
	if s.inFlight > s.peak {
		s.peak = s.inFlight
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()
	}()

	class := scaleClassOf(id)
	if class == scaleDead {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	timer := time.NewTimer(s.latency(id, class) / time.Duration(s.factor))
	defer timer.Stop()
	select {
	case <-timer.C:
		return &coordv1.HighWaterMark{LastEventTimestamp: timestamppb.Now()}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *scaleCollector) callsOf(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[id]
}

func (s *scaleCollector) peakInFlight() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak
}

// TestE2EScaleFailures runs decision 16's capacity model end to end: one
// poller, 20,000 signals, 10% dead. It is the falsifier for S1-E3.
func TestE2EScaleFailures(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test skipped under -short")
	}
	if raceEnabled {
		t.Skip("scale test skipped under -race: its time bounds assume normal speed")
	}
	tiers := []struct {
		name     string
		n        int
		factor   int
		interval int // poll_interval_seconds
		timeout  int // timeout_seconds
		enabled  bool
		why      string
	}{
		{name: "scaled", n: 20000, factor: 10, interval: 30, timeout: 1, enabled: true},
		{
			name: "real time", n: 20000, factor: 1, interval: 300, timeout: 10,
			enabled: os.Getenv("TSIGMA_SCALE") == "1",
			why:     "real-time scale tier runs only with TSIGMA_SCALE=1",
		},
	}
	for _, tc := range tiers {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.enabled {
				t.Skip(tc.why)
			}
			runScaleTier(t, tc.n, tc.factor, tc.interval, tc.timeout)
		})
	}
}

func runScaleTier(t *testing.T, n, factor, interval, timeout int) {
	t.Helper()
	core := startCore(t, e2eTokens())

	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("scale-%05d", i)
		sig := pollableSignal(id)
		coll, ok := sig.Metadata["collection"].(map[string]any)
		if !ok {
			t.Fatalf("pollableSignal(%q) collection block is %T, want map[string]any", id, sig.Metadata["collection"])
		}
		coll["poll_interval_seconds"] = interval
		coll["timeout_seconds"] = timeout
		upsertSignal(t, core, sig)
		ids = append(ids, id)
	}

	collector := newScaleCollector(factor)
	stop := startPoller(t, core.Addr, e2eToken, collector)
	defer stop()

	cps := core.App.Store().Checkpoints()
	var lastMiss string
	check := func() bool {
		for _, id := range ids {
			switch scaleClassOf(id) {
			case scaleDead:
				st, ok := cps.State(id, signals.MethodHTTPPull)
				if !ok {
					lastMiss = fmt.Sprintf("dead signal %s has no poll state", id)
					return false
				}
				if st.ConsecutiveErrors < 1 {
					lastMiss = fmt.Sprintf("dead signal %s ConsecutiveErrors = %d, want >= 1", id, st.ConsecutiveErrors)
					return false
				}
				if st.LastErrorKind != signals.FailurePoll {
					lastMiss = fmt.Sprintf("dead signal %s LastErrorKind = %q, want %q", id, st.LastErrorKind, signals.FailurePoll)
					return false
				}
				if !strings.Contains(st.LastError, "deadline") {
					lastMiss = fmt.Sprintf("dead signal %s LastError = %q, want it to mention the deadline", id, st.LastError)
					return false
				}
			default:
				if collector.callsOf(id) < 1 {
					lastMiss = fmt.Sprintf("signal %s never collected", id)
					return false
				}
				if _, ok := cps.Get(id, signals.MethodHTTPPull); !ok {
					lastMiss = fmt.Sprintf("signal %s collected but no mark stored", id)
					return false
				}
			}
		}
		return true
	}

	bound := time.Duration(interval)*time.Second + 10*time.Second
	waitForWithin(t, fmt.Sprintf("all %d signals collected or failed on deadline within %v", n, bound), bound, check)
	if !check() {
		t.Fatalf("after wait: %s", lastMiss)
	}

	if peak := collector.peakInFlight(); peak > client.DefaultWorkers {
		t.Errorf("peak in-flight collects = %d, want <= worker count %d", peak, client.DefaultWorkers)
	}
	if peak := collector.peakInFlight(); peak < 1 {
		t.Errorf("peak in-flight collects = %d, want >= 1", peak)
	}

	// Sanity on the model itself: every class must be represented.
	var counts [3]int
	for _, id := range ids {
		counts[scaleClassOf(id)]++
	}
	for c, got := range counts {
		if got == 0 {
			t.Errorf("latency class %d has no signals in %d ids", c, n)
		}
	}
}
