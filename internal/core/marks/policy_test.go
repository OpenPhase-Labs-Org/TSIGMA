package marks_test

// ASSUMPTIONS:
// - Package internal/core/marks exports NewPolicy(opts Options) *Policy.
// - marks.Options has fields Clock clock.Clock, Checkpoints *signals.CheckpointStore,
//   Owners marks.Owners and Signals marks.Signals. A nil Clock means clock.Real().
// - marks.Owners is an interface { Holds(pollerID, signalID string) bool }. It answers
//   "currently assigned, or grace period not expired" (assign.Engine.Holds in production),
//   so grace expiry itself is the Owners implementation's job, not the policy's.
// - marks.Signals is an interface { Exists(signalID string) bool } (backed by signals.Store
//   in production).
// - (*Policy).Report(pollerID, signalID string, method, mark signals.HighWaterMark) (bool, error)
//   where method has the type of signals.MethodHTTPPull and the bool reports acceptance.
// - A report for an unknown signal returns an error wrapping signals.ErrNotFound, checked
//   before ownership.
// - A report from a poller that does not hold the signal returns an error wrapping the
//   sentinel marks.ErrNotOwner and stores nothing.
// - An older or equal mark returns (false, nil) and leaves the stored mark unchanged.
// - A checkpoint Put failure is returned wrapped (errors.Is works) with accepted == false.
// - (*Policy).Mark(signalID, method) (signals.HighWaterMark, bool) reads the shared
//   CheckpointStore (no separate cache); it is the source for the assignment's mark.

import (
	"errors"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock/clocktest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/marks"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

type policyTestOwners struct {
	held map[string]string // signalID -> pollerID
}

func (o *policyTestOwners) Holds(pollerID, signalID string) bool {
	owner, ok := o.held[signalID]
	return ok && owner == pollerID
}

type policyTestSignals struct {
	known map[string]bool
}

func (s *policyTestSignals) Exists(signalID string) bool {
	return s.known[signalID]
}

type policyTestRig struct {
	policy  *marks.Policy
	clock   *clocktest.Fake
	cps     *signals.CheckpointStore
	owners  *policyTestOwners
	signals *policyTestSignals
}

func newPolicyForTest(t *testing.T, opts ...signals.CheckpointOption) *policyTestRig {
	t.Helper()
	clk := clocktest.NewFake()
	cps := signals.NewCheckpointStore(opts...)
	owners := &policyTestOwners{held: map[string]string{"sig-1": "poller-a"}}
	sigs := &policyTestSignals{known: map[string]bool{"sig-1": true}}
	p := marks.NewPolicy(marks.Options{
		Clock:       clk,
		Checkpoints: cps,
		Owners:      owners,
		Signals:     sigs,
	})
	if p == nil {
		t.Fatal("NewPolicy returned nil")
	}
	return &policyTestRig{policy: p, clock: clk, cps: cps, owners: owners, signals: sigs}
}

func policyTestTime(t time.Time) *time.Time {
	return &t
}

func policyTestMark(ts time.Time) signals.HighWaterMark {
	return signals.HighWaterMark{LastEventTimestamp: policyTestTime(ts)}
}

func TestPolicyAcceptsHolder(t *testing.T) {
	r := newPolicyForTest(t)
	method := signals.MethodHTTPPull
	ts := clocktest.Epoch.Add(-time.Minute)

	accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(ts))
	if err != nil {
		t.Fatalf("Report: unexpected error %v", err)
	}
	if !accepted {
		t.Fatal("Report: mark from assigned poller not accepted")
	}
	got, ok := r.cps.Get("sig-1", method)
	if !ok {
		t.Fatal("checkpoint not stored")
	}
	if got.LastEventTimestamp == nil || !got.LastEventTimestamp.Equal(ts) {
		t.Fatalf("stored LastEventTimestamp = %v, want %v", got.LastEventTimestamp, ts)
	}
}

func TestPolicyRejectsNonHolder(t *testing.T) {
	r := newPolicyForTest(t)
	method := signals.MethodHTTPPull
	ts := clocktest.Epoch.Add(-time.Minute)

	accepted, err := r.policy.Report("poller-b", "sig-1", method, policyTestMark(ts))
	if !errors.Is(err, marks.ErrNotOwner) {
		t.Fatalf("Report err = %v, want errors.Is ErrNotOwner", err)
	}
	if accepted {
		t.Fatal("Report: mark from non-owner accepted")
	}
	if _, ok := r.cps.Get("sig-1", method); ok {
		t.Fatal("checkpoint stored for non-owner report")
	}
}

func TestPolicyAcceptsInGrace(t *testing.T) {
	// The Owners implementation reports a disconnected poller still inside its
	// grace period as holding the signal; the policy must accept its mark.
	r := newPolicyForTest(t)
	r.owners.held["sig-1"] = "poller-grace"
	method := signals.MethodHTTPPull
	ts := clocktest.Epoch.Add(-time.Minute)

	accepted, err := r.policy.Report("poller-grace", "sig-1", method, policyTestMark(ts))
	if err != nil || !accepted {
		t.Fatalf("Report = (%v, %v), want (true, nil)", accepted, err)
	}

	// Once Owners no longer reports it (grace expired), its marks are rejected.
	delete(r.owners.held, "sig-1")
	later := ts.Add(time.Second)
	accepted, err = r.policy.Report("poller-grace", "sig-1", method, policyTestMark(later))
	if !errors.Is(err, marks.ErrNotOwner) {
		t.Fatalf("Report after grace err = %v, want errors.Is ErrNotOwner", err)
	}
	if accepted {
		t.Fatal("Report after grace accepted")
	}
	got, _ := r.cps.Get("sig-1", method)
	if got.LastEventTimestamp == nil || !got.LastEventTimestamp.Equal(ts) {
		t.Fatalf("stored LastEventTimestamp = %v, want unchanged %v", got.LastEventTimestamp, ts)
	}
}

func TestPolicyStrictlyLater(t *testing.T) {
	base := clocktest.Epoch.Add(-time.Hour)
	tests := []struct {
		name         string
		next         time.Time
		wantAccepted bool
		wantStored   time.Time
	}{
		{name: "later accepted", next: base.Add(time.Second), wantAccepted: true, wantStored: base.Add(time.Second)},
		{name: "equal ignored", next: base, wantAccepted: false, wantStored: base},
		{name: "older ignored", next: base.Add(-time.Second), wantAccepted: false, wantStored: base},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newPolicyForTest(t)
			method := signals.MethodHTTPPull
			accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(base))
			if err != nil || !accepted {
				t.Fatalf("first Report = (%v, %v), want (true, nil)", accepted, err)
			}

			accepted, err = r.policy.Report("poller-a", "sig-1", method, policyTestMark(tc.next))
			if err != nil {
				t.Fatalf("second Report: unexpected error %v", err)
			}
			if accepted != tc.wantAccepted {
				t.Fatalf("second Report accepted = %v, want %v", accepted, tc.wantAccepted)
			}
			got, ok := r.cps.Get("sig-1", method)
			if !ok {
				t.Fatal("checkpoint missing")
			}
			if got.LastEventTimestamp == nil || !got.LastEventTimestamp.Equal(tc.wantStored) {
				t.Fatalf("stored LastEventTimestamp = %v, want %v", got.LastEventTimestamp, tc.wantStored)
			}
		})
	}
}

func TestPolicyIgnoredKeepsLastPoll(t *testing.T) {
	r := newPolicyForTest(t)
	method := signals.MethodHTTPPull
	ts := clocktest.Epoch.Add(-time.Minute)
	if accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(ts)); err != nil || !accepted {
		t.Fatalf("first Report = (%v, %v), want (true, nil)", accepted, err)
	}

	r.clock.Advance(10 * time.Second)
	if accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(ts)); err != nil || accepted {
		t.Fatalf("equal Report = (%v, %v), want (false, nil)", accepted, err)
	}
	got, _ := r.cps.Get("sig-1", method)
	if got.LastSuccessfulPoll == nil || !got.LastSuccessfulPoll.Equal(clocktest.Epoch) {
		t.Fatalf("LastSuccessfulPoll = %v, want unchanged %v", got.LastSuccessfulPoll, clocktest.Epoch)
	}
}

func TestPolicyCapsFuture(t *testing.T) {
	tests := []struct {
		name string
		ts   time.Time
		want time.Time
	}{
		{name: "future capped", ts: clocktest.Epoch.Add(time.Hour), want: clocktest.Epoch},
		{name: "one nanosecond ahead capped", ts: clocktest.Epoch.Add(time.Nanosecond), want: clocktest.Epoch},
		{name: "exactly now kept", ts: clocktest.Epoch, want: clocktest.Epoch},
		{name: "past kept", ts: clocktest.Epoch.Add(-time.Second), want: clocktest.Epoch.Add(-time.Second)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newPolicyForTest(t)
			method := signals.MethodHTTPPull
			accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(tc.ts))
			if err != nil || !accepted {
				t.Fatalf("Report = (%v, %v), want (true, nil)", accepted, err)
			}
			got, _ := r.cps.Get("sig-1", method)
			if got.LastEventTimestamp == nil || !got.LastEventTimestamp.Equal(tc.want) {
				t.Fatalf("stored LastEventTimestamp = %v, want %v", got.LastEventTimestamp, tc.want)
			}
		})
	}
}

func TestPolicyCappedThenLater(t *testing.T) {
	r := newPolicyForTest(t)
	method := signals.MethodHTTPPull
	if accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(clocktest.Epoch.Add(time.Hour))); err != nil || !accepted {
		t.Fatalf("future Report = (%v, %v), want (true, nil)", accepted, err)
	}

	r.clock.Advance(time.Minute)
	next := clocktest.Epoch.Add(30 * time.Second)
	accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(next))
	if err != nil || !accepted {
		t.Fatalf("later Report = (%v, %v), want (true, nil)", accepted, err)
	}
	got, _ := r.cps.Get("sig-1", method)
	if got.LastEventTimestamp == nil || !got.LastEventTimestamp.Equal(next) {
		t.Fatalf("stored LastEventTimestamp = %v, want %v", got.LastEventTimestamp, next)
	}
}

func TestPolicySetsLastPoll(t *testing.T) {
	r := newPolicyForTest(t)
	method := signals.MethodHTTPPull

	reported := policyTestMark(clocktest.Epoch.Add(-time.Hour))
	reported.LastSuccessfulPoll = policyTestTime(clocktest.Epoch.Add(-24 * time.Hour))
	if accepted, err := r.policy.Report("poller-a", "sig-1", method, reported); err != nil || !accepted {
		t.Fatalf("first Report = (%v, %v), want (true, nil)", accepted, err)
	}
	got, _ := r.cps.Get("sig-1", method)
	if got.LastSuccessfulPoll == nil || !got.LastSuccessfulPoll.Equal(clocktest.Epoch) {
		t.Fatalf("first LastSuccessfulPoll = %v, want %v", got.LastSuccessfulPoll, clocktest.Epoch)
	}

	r.clock.Advance(5 * time.Minute)
	if accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(clocktest.Epoch)); err != nil || !accepted {
		t.Fatalf("second Report = (%v, %v), want (true, nil)", accepted, err)
	}
	got, _ = r.cps.Get("sig-1", method)
	want := clocktest.Epoch.Add(5 * time.Minute)
	if got.LastSuccessfulPoll == nil || !got.LastSuccessfulPoll.Equal(want) {
		t.Fatalf("second LastSuccessfulPoll = %v, want %v", got.LastSuccessfulPoll, want)
	}
}

func TestPolicyUnknownSignal(t *testing.T) {
	r := newPolicyForTest(t)
	method := signals.MethodHTTPPull
	r.owners.held["sig-unknown"] = "poller-a"

	accepted, err := r.policy.Report("poller-a", "sig-unknown", method, policyTestMark(clocktest.Epoch.Add(-time.Minute)))
	if !errors.Is(err, signals.ErrNotFound) {
		t.Fatalf("Report err = %v, want errors.Is signals.ErrNotFound", err)
	}
	if accepted {
		t.Fatal("Report for unknown signal accepted")
	}
	if _, ok := r.cps.Get("sig-unknown", method); ok {
		t.Fatal("checkpoint stored for unknown signal")
	}
}

func TestPolicyPutFailure(t *testing.T) {
	errPut := errors.New("put failed")
	r := newPolicyForTest(t, signals.WithPutError(errPut))
	method := signals.MethodHTTPPull

	accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(clocktest.Epoch.Add(-time.Minute)))
	if !errors.Is(err, errPut) {
		t.Fatalf("Report err = %v, want errors.Is put error", err)
	}
	if accepted {
		t.Fatal("Report accepted despite Put failure")
	}
	if _, ok := r.policy.Mark("sig-1", method); ok {
		t.Fatal("Mark present despite Put failure")
	}
}

func TestPolicyMarkReadsStore(t *testing.T) {
	r := newPolicyForTest(t)
	method := signals.MethodHTTPPull

	if _, ok := r.policy.Mark("sig-1", method); ok {
		t.Fatal("Mark present before any report")
	}

	ts := clocktest.Epoch.Add(-time.Minute)
	if accepted, err := r.policy.Report("poller-a", "sig-1", method, policyTestMark(ts)); err != nil || !accepted {
		t.Fatalf("Report = (%v, %v), want (true, nil)", accepted, err)
	}
	got, ok := r.policy.Mark("sig-1", method)
	if !ok {
		t.Fatal("Mark absent after accepted report")
	}
	if got.LastEventTimestamp == nil || !got.LastEventTimestamp.Equal(ts) {
		t.Fatalf("Mark LastEventTimestamp = %v, want %v", got.LastEventTimestamp, ts)
	}
	if got.LastSuccessfulPoll == nil || !got.LastSuccessfulPoll.Equal(clocktest.Epoch) {
		t.Fatalf("Mark LastSuccessfulPoll = %v, want %v", got.LastSuccessfulPoll, clocktest.Epoch)
	}

	// A mark written to the shared CheckpointStore directly is what Mark returns:
	// the policy keeps no separate cache.
	direct := policyTestMark(clocktest.Epoch.Add(-2 * time.Hour))
	if err := r.cps.Put("sig-1", method, direct); err != nil {
		t.Fatalf("direct Put: %v", err)
	}
	got, ok = r.policy.Mark("sig-1", method)
	if !ok || got.LastEventTimestamp == nil || !got.LastEventTimestamp.Equal(*direct.LastEventTimestamp) {
		t.Fatalf("Mark after direct Put = (%v, %v), want %v", got.LastEventTimestamp, ok, *direct.LastEventTimestamp)
	}
}
