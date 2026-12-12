package e2e

// ASSUMPTIONS:
// - coreapp.Config.Tokens is a token -> poller id map and is passed straight to coord.NewTokenIdentities.
// - (*coreapp.App).Serve returns once its ctx is cancelled, and stops serving on the listener it was given.
// - poller.Serve returns nil once its ctx is cancelled.
// - A sole signal on the default 300s interval has its first collect scheduled at offset 0 of the interval.
// - The stored mark keeps the LastFilename the poller reported, and the core sets LastSuccessfulPoll.

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/poller"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/settings"
	coreapp "github.com/OpenPhase-Labs-Org/tsigma/internal/core/app"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// e2eWaitTimeout bounds every real-time wait in the e2e tests.
const e2eWaitTimeout = 15 * time.Second

// e2eStopTimeout bounds how long Stop waits for a Serve or Run goroutine to return.
const e2eStopTimeout = 10 * time.Second

// waitFor polls cond in real time until it holds or e2eWaitTimeout passes.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	waitForWithin(t, what, e2eWaitTimeout, cond)
}

// waitForWithin polls cond in real time until it holds or d passes.
func waitForWithin(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// coreHandle is a core App serving on a loopback listener.
type coreHandle struct {
	Addr string
	App  *coreapp.App

	t *testing.T // reports an error Serve returns on Stop

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan error
}

// e2eTimezone is the installation zone the e2e core uses, so the tests do not
// depend on the zone of the machine they run on.
const e2eTimezone = "America/New_York"

// startCore builds a core App with the given token -> poller id map and serves it on 127.0.0.1.
// Each opt adjusts the Config before New, e.g. func(c *coreapp.Config) { c.GracePeriod = time.Second }.
func startCore(t *testing.T, tokens map[string]string, opts ...func(*coreapp.Config)) *coreHandle {
	t.Helper()
	cfg := coreapp.Config{Tokens: tokens, DefaultTimezone: e2eTimezone}
	cfg.PollerMethods = make(map[string]string, len(tokens))
	for _, id := range tokens {
		cfg.PollerMethods[id] = e2eMethodID
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	a := coreapp.New(cfg)
	maxtime, err := a.Store().ControllerType(signals.ControllerTypeMaxTime)
	if err != nil {
		t.Fatalf("ControllerType(%q): %v", signals.ControllerTypeMaxTime, err)
	}
	maxtime.MethodID = e2eMethodID
	if err := a.Store().UpsertControllerType(maxtime); err != nil {
		t.Fatalf("UpsertControllerType(%q): %v", signals.ControllerTypeMaxTime, err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	h := &coreHandle{Addr: lis.Addr().String(), App: a, t: t}
	h.serve(lis)
	t.Cleanup(h.Stop)
	return h
}

func (h *coreHandle) serve(lis net.Listener) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	h.mu.Lock()
	h.cancel = cancel
	h.done = done
	h.mu.Unlock()
	go func() {
		done <- h.App.Serve(ctx, lis)
	}()
}

// Stop ends Serve and waits for it to return. Calling it again is harmless.
func (h *coreHandle) Stop() {
	h.mu.Lock()
	cancel, done := h.cancel, h.done
	h.cancel, h.done = nil, nil
	h.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			h.t.Errorf("core Serve returned %v, want nil after Stop", err)
		}
	case <-time.After(e2eStopTimeout):
	}
}

// Restart stops Serve and serves the SAME App again on the same address, so its store survives.
func (h *coreHandle) Restart(t *testing.T) {
	t.Helper()
	h.Stop()
	var lis net.Listener
	waitFor(t, "re-listen on "+h.Addr, func() bool {
		l, err := net.Listen("tcp", h.Addr)
		if err != nil {
			return false
		}
		lis = l
		return true
	})
	h.serve(lis)
}

// e2eMethodID is the method id every e2e poller declares in Hello.
const e2eMethodID = "maxtime"

// startPoller runs poller.Serve against the core at addr until the returned stop is called
// or the test ends.
func startPoller(t *testing.T, addr, token string, c poller.Collector) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		s := settings.Settings{Host: addr, Token: token, MethodID: e2eMethodID}
		done <- poller.Serve(ctx, s, c, poller.Info{})
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("poller.Serve returned %v, want nil after stop", err)
				}
			case <-time.After(e2eStopTimeout):
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// stubCollector is a Collector that waits a fixed delay, records the call and returns a mark
// with a fresh LastEventTimestamp so the core accepts every later mark.
type stubCollector struct {
	delay time.Duration

	mu    sync.Mutex
	calls map[string]int
}

func newStubCollector(delay time.Duration) *stubCollector {
	return &stubCollector{delay: delay, calls: map[string]int{}}
}

func (s *stubCollector) Collect(ctx context.Context, a *methodv1.Endpoint) (*methodv1.HighWaterMark, error) {
	if s.delay > 0 {
		timer := time.NewTimer(s.delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	id := a.GetDeviceId()
	s.mu.Lock()
	s.calls[id]++
	n := s.calls[id]
	s.mu.Unlock()
	return &methodv1.HighWaterMark{
		LastFilename:       stubFilename(id, n),
		LastEventTimestamp: timestamppb.Now(),
	}, nil
}

// Calls reports how many collects of signalID have completed.
func (s *stubCollector) Calls(signalID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[signalID]
}

// Total reports how many collects have completed across all signals.
func (s *stubCollector) Total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, n := range s.calls {
		total += n
	}
	return total
}

// stubFilename is the LastFilename the stub reports for the nth collect of signalID.
func stubFilename(signalID string, n int) string {
	return fmt.Sprintf("%s-%d.dat", signalID, n)
}

// pollableSignal is a signal the core treats as pollable (method http_pull).
func pollableSignal(id string) signals.Signal {
	return signals.Signal{
		SignalID:         id,
		PrimaryStreet:    "Peachtree St",
		ControllerTypeID: signals.ControllerTypeMaxTime,
		Enabled:          true,
		IPAddress:        netip.MustParseAddr("192.0.2.10"),
		Metadata: map[string]any{
			"collection": map[string]any{"method": signals.MethodHTTPPull},
		},
	}
}

// upsertSignal stores sig in the core, failing the test on error.
func upsertSignal(t *testing.T, core *coreHandle, sig signals.Signal) {
	t.Helper()
	if err := core.App.Store().Upsert(sig); err != nil {
		t.Fatalf("upsert %s: %v", sig.SignalID, err)
	}
}

// waitForStoredMark waits until the core's checkpoint store holds a mark for signalID.
func waitForStoredMark(t *testing.T, core *coreHandle, signalID string) signals.HighWaterMark {
	t.Helper()
	var mark signals.HighWaterMark
	waitFor(t, "stored mark for "+signalID, func() bool {
		m, ok := core.App.Store().Checkpoints().Get(signalID, signals.MethodHTTPPull)
		if ok {
			mark = m
		}
		return ok
	})
	return mark
}
