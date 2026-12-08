package coord

// Phase R - the core records poll results.
//
// ASSUMPTIONS:
// - h.Clock.Advance(d time.Duration) moves the fake clock; it is advanced by an hour first so
//   that Now()-1m is a valid past mark, as in server_stream_test.go.
// - h.Store.Checkpoints().State(id, method) returns (PollState, bool) and Failures(id) returns
//   []signals.Failure, newest first.
// - Failure.At is a time.Time; Failure.Reason, Failure.Method and PollState.LastError compare
//   with plain strings; ConsecutiveErrors and ConsecutiveSilentCycles are integers.
// - RecordSuccess resets ConsecutiveErrors to 0 and, when the mark advanced, ConsecutiveSilentCycles
//   to 0; a mark that does not advance adds one silent cycle.
// - Policy.Report answers a mark equal to the stored one with advanced=false and no error, so the
//   core sends no MarkRejected for it.
// - An accepted MarkReport and a recorded PollFailure get no response; the state is polled with
//   waitFor.
// - Every reconcile follows a store change; AddSignal on a second id is a sync point that a
//   reconcile ran after the earlier upserts.
// - A signal with no metadata is unpollable with signals.ReasonNoCollection; an enabled signal
//   with no IP address is unpollable with signals.ReasonNoAddress.

import (
	"net/netip"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	coordv1 "github.com/OpenPhase-Labs-Org/tsigma/gen/tsigma/coord/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

// pollFailureRequest builds a PollFailure for signalID with the harness method and no time.
func pollFailureRequest(signalID, reason string) *coordv1.ConnectRequest {
	return &coordv1.ConnectRequest{Payload: &coordv1.ConnectRequest_PollFailure{
		PollFailure: &coordv1.PollFailure{
			SignalId: signalID,
			Method:   harnessMethod,
			Reason:   reason,
		},
	}}
}

// pollStateUpsert writes sig to the store and fails the test on an error.
func pollStateUpsert(t *testing.T, h *harness, sig signals.Signal) {
	t.Helper()
	if err := h.Store.Upsert(sig); err != nil {
		t.Fatalf("Upsert(%q): %v", sig.SignalID, err)
	}
}

// pollStateOpen advances the clock an hour, adds the signals and opens a stream for tok-1.
func pollStateOpen(t *testing.T, ids ...string) (*harness, coordv1.CoordinationService_ConnectClient) {
	t.Helper()
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	h.Clock.Advance(time.Hour)
	for _, id := range ids {
		h.AddSignal(t, id)
	}
	stream, _ := streamOpen(t, h, "tok-1")
	return h, stream
}

// pollStateErrorsAt waits until the signal's ConsecutiveErrors equals want.
func pollStateErrorsAt(t *testing.T, h *harness, id string, want int) {
	t.Helper()
	cp := h.Store.Checkpoints()
	waitFor(t, "consecutive errors to reach the expected count", func() bool {
		st, ok := cp.State(id, harnessMethod)
		return ok && int(st.ConsecutiveErrors) == want
	})
}

func TestPollFailureRecorded(t *testing.T) {
	h, stream := pollStateOpen(t, "s1")
	at := h.Clock.Now().Add(-2 * time.Minute)
	req := pollFailureRequest("s1", "connection refused")
	req.GetPollFailure().At = timestamppb.New(at)
	sendRequest(t, stream, req)

	pollStateErrorsAt(t, h, "s1", 1)
	st, _ := h.Store.Checkpoints().State("s1", harnessMethod)
	if st.LastError != "connection refused" {
		t.Errorf("LastError = %q, want %q", st.LastError, "connection refused")
	}
	if st.LastErrorKind != signals.FailurePoll {
		t.Errorf("LastErrorKind = %q, want %q", st.LastErrorKind, signals.FailurePoll)
	}
	if st.LastErrorTime == nil || !st.LastErrorTime.Equal(at) {
		t.Errorf("LastErrorTime = %v, want the message time %v", st.LastErrorTime, at)
	}
	got := h.Store.Checkpoints().Failures("s1")
	if len(got) != 1 {
		t.Fatalf("Failures(s1) has %d entries, want 1: %+v", len(got), got)
	}
	f := got[0]
	if f.SignalID != "s1" || f.Method != harnessMethod || f.Kind != signals.FailurePoll ||
		f.Reason != "connection refused" || !f.At.Equal(at) {
		t.Errorf("failure = %+v, want s1/%s kind poll reason %q at %v", f, harnessMethod, "connection refused", at)
	}
}

func TestPollFailureNoAt(t *testing.T) {
	h, stream := pollStateOpen(t, "s1")
	now := h.Clock.Now()
	sendRequest(t, stream, pollFailureRequest("s1", "timeout"))

	pollStateErrorsAt(t, h, "s1", 1)
	got := h.Store.Checkpoints().Failures("s1")
	if len(got) != 1 {
		t.Fatalf("Failures(s1) has %d entries, want 1: %+v", len(got), got)
	}
	if !got[0].At.Equal(now) {
		t.Errorf("failure At = %v, want the clock's now %v when the message has no time", got[0].At, now)
	}
}

func TestPollFailureNonHolder(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1", "tok-2": "p2"})
	h.Clock.Advance(time.Hour)
	h.AddSignal(t, "s1")
	s1, _ := streamOpen(t, h, "tok-1")
	s2, _ := streamOpen(t, h, "tok-2")

	owner, ok := h.Engine.Owner("s1")
	if !ok {
		t.Fatalf("Engine.Owner(s1): no owner with two pollers connected")
	}
	other := s2
	if owner == "p2" {
		other = s1
	}
	sendRequest(t, other, pollFailureRequest("s1", "connection refused"))

	rej := streamRecvRejected(t, other)
	if rej.GetSignalId() != "s1" {
		t.Errorf("MarkRejected signal = %q, want s1", rej.GetSignalId())
	}
	if got := h.Store.Checkpoints().Failures("s1"); len(got) != 0 {
		t.Errorf("Failures(s1) = %+v, want none from a poller that does not hold s1", got)
	}
	if st, ok := h.Store.Checkpoints().State("s1", harnessMethod); ok && st.ConsecutiveErrors != 0 {
		t.Errorf("ConsecutiveErrors = %d, want 0 after a non-holder's failure", st.ConsecutiveErrors)
	}
}

func TestPollStateMarkAdvanced(t *testing.T) {
	h, stream := pollStateOpen(t, "s1")
	sendRequest(t, stream, pollFailureRequest("s1", "timeout"))
	pollStateErrorsAt(t, h, "s1", 1)

	sendRequest(t, stream, markReportRequest("s1", eventMark(h.Clock.Now().Add(-time.Minute))))
	pollStateErrorsAt(t, h, "s1", 0)
	st, _ := h.Store.Checkpoints().State("s1", harnessMethod)
	if st.ConsecutiveSilentCycles != 0 {
		t.Errorf("ConsecutiveSilentCycles = %d, want 0 after a mark that advanced", st.ConsecutiveSilentCycles)
	}
}

func TestPollStateSilentMark(t *testing.T) {
	h, stream := pollStateOpen(t, "s1")
	mark := h.Clock.Now().Add(-time.Minute)
	sendRequest(t, stream, markReportRequest("s1", eventMark(mark)))
	cp := h.Store.Checkpoints()
	waitFor(t, "first mark stored", func() bool {
		_, ok := cp.State("s1", harnessMethod)
		return ok
	})

	sendRequest(t, stream, markReportRequest("s1", eventMark(mark)))
	waitFor(t, "a mark that does not advance to count as a silent poll", func() bool {
		st, ok := cp.State("s1", harnessMethod)
		return ok && int(st.ConsecutiveSilentCycles) == 1
	})
	if got := cp.Failures("s1"); len(got) != 0 {
		t.Errorf("Failures(s1) = %+v, want none: a silent poll is not a failure", got)
	}
}

func TestPollStateConfigOnce(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	h.Clock.Advance(time.Hour)
	h.AddSignal(t, "s1")
	disabled := signals.Signal{
		SignalID:         "s1",
		PrimaryStreet:    "Peachtree St",
		ControllerTypeID: signals.ControllerTypeMaxTime,
		Enabled:          false,
		IPAddress:        netip.MustParseAddr(harnessSignalIP),
		Metadata:         map[string]any{"collection": map[string]any{"method": harnessMethod}},
	}
	pollStateUpsert(t, h, disabled)

	cp := h.Store.Checkpoints()
	waitFor(t, "a config failure for the disabled signal", func() bool {
		return len(cp.Failures("s1")) >= 1
	})
	got := cp.Failures("s1")
	f := got[0]
	if f.Kind != signals.FailureConfig || f.Reason != string(signals.ReasonDisabled) || f.Method != harnessMethod {
		t.Errorf("failure = %+v, want kind config reason %q method %q", f, signals.ReasonDisabled, harnessMethod)
	}

	// The same reason again, then another reconcile: no second failure.
	disabled.PrimaryStreet = "Peachtree Rd"
	pollStateUpsert(t, h, disabled)
	h.AddSignal(t, "s2")
	if got := cp.Failures("s1"); len(got) != 1 {
		t.Fatalf("Failures(s1) has %d entries after an unchanged reason, want 1: %+v", len(got), got)
	}

	// A different reason is recorded once more.
	noAddr := disabled
	noAddr.Enabled = true
	noAddr.IPAddress = netip.Addr{}
	pollStateUpsert(t, h, noAddr)
	waitFor(t, "a second config failure when the reason changes", func() bool {
		return len(cp.Failures("s1")) == 2
	})
	newest := cp.Failures("s1")[0]
	if newest.Kind != signals.FailureConfig || newest.Reason != string(signals.ReasonNoAddress) {
		t.Errorf("newest failure = %+v, want kind config reason %q", newest, signals.ReasonNoAddress)
	}
}

func TestPollStateConfigNoMethod(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	h.Clock.Advance(time.Hour)
	pollStateUpsert(t, h, signals.Signal{
		SignalID:         "s1",
		PrimaryStreet:    "Peachtree St",
		ControllerTypeID: signals.ControllerTypeMaxTime,
		Enabled:          true,
		IPAddress:        netip.MustParseAddr(harnessSignalIP),
	})
	cp := h.Store.Checkpoints()
	waitFor(t, "a config failure for a signal with no collection block", func() bool {
		return len(cp.Failures("s1")) == 1
	})
	f := cp.Failures("s1")[0]
	if f.Method != "" || f.Kind != signals.FailureConfig || f.Reason != string(signals.ReasonNoCollection) {
		t.Errorf("failure = %+v, want method \"\" kind config reason %q", f, signals.ReasonNoCollection)
	}
}

func TestPollStateStaysAssigned(t *testing.T) {
	h, stream := pollStateOpen(t, "s1")
	for i := 0; i < 3; i++ {
		sendRequest(t, stream, pollFailureRequest("s1", "connection refused"))
	}
	pollStateErrorsAt(t, h, "s1", 3)

	owner, ok := h.Engine.Owner("s1")
	if !ok || owner != "p1" {
		t.Errorf("Engine.Owner(s1) = %q, %v; want p1, true while its polls keep failing", owner, ok)
	}
	if got := len(h.Store.Checkpoints().Failures("s1")); got != 3 {
		t.Errorf("Failures(s1) has %d entries, want 3", got)
	}
}
