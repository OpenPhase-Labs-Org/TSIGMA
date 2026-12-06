package coord

// ASSUMPTIONS:
// - harness_test.go (D1) is reused as is: newHarness, Connect, AddSignal, AddSignalWithCollection,
//   helloRequest, sendRequest, recvWithin, harnessMethod, harnessWait and the fields Clock, Store,
//   Engine are used exactly as declared there.
// - assertTimestamp(t, name, got *timestamppb.Timestamp, want *time.Time) is declared in
//   server_connect_test.go and is called, not redefined.
// - clocktest.Fake.Advance(d time.Duration) moves the fake clock and fires due timers.
// - signals.Store.Delete(id string) error removes a signal and publishes a change event.
// - assign.Engine.Assignment(pollerID) returns the poller's signal ids as a []string.
// - assign.DefaultGracePeriod is the grace period the harness Engine uses (30s); the Server ticks the
//   Engine roughly every second of fake time, so tests advance the clock in steps and poll the Engine.
// - A JSON-style float64 poll_interval_seconds in the collection block is accepted by the Store.
// - A MarkReport that is accepted produces no response message on the stream.
// - After CloseSend the server finishes processing every message already sent before the stream
//   ends with io.EOF, so a report sent before CloseSend has been applied once EOF is seen.
// - When a held mark is rejected the MarkRejected may arrive before or after the FullAssignment.
// - Clock is advanced by an hour before marks are built so a mark of Now()-1m is a valid past time.

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	coordv1 "github.com/OpenPhase-Labs-Org/tsigma/gen/tsigma/coord/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/assign"
)

const streamTick = time.Second

func withPutError(err error) harnessOption {
	return func(c *harnessConfig) { c.putErr = err }
}

// eventMark is a high-water mark at last event time ts.
func eventMark(ts time.Time) *coordv1.HighWaterMark {
	return &coordv1.HighWaterMark{LastEventTimestamp: timestamppb.New(ts)}
}

func streamMark(signalID string, ts time.Time) *coordv1.MarkReport {
	return &coordv1.MarkReport{SignalId: signalID, Method: harnessMethod, Mark: eventMark(ts)}
}

// streamOpen connects with token, says Hello and requires a FullAssignment back.
func streamOpen(t *testing.T, h *harness, token string) (coordv1.CoordinationService_ConnectClient, *coordv1.FullAssignment) {
	t.Helper()
	stream := h.Connect(t, token)
	return stream, helloAndAssignment(t, stream)
}

// streamRecvChange receives one message and requires it to be an AssignmentChange.
func streamRecvChange(t *testing.T, stream coordv1.CoordinationService_ConnectClient) *coordv1.AssignmentChange {
	t.Helper()
	resp, err := recvWithin(t, stream)
	if err != nil {
		t.Fatalf("Recv: %v, want AssignmentChange", err)
	}
	change := resp.GetAssignmentChange()
	if change == nil {
		t.Fatalf("response = %v, want AssignmentChange", resp)
	}
	return change
}

// streamRecvRejected receives messages, skipping AssignmentChanges, until a
// MarkRejected arrives.
func streamRecvRejected(t *testing.T, stream coordv1.CoordinationService_ConnectClient) *coordv1.MarkRejected {
	t.Helper()
	for {
		resp, err := recvWithin(t, stream)
		if err != nil {
			t.Fatalf("Recv: %v, want MarkRejected (stream must stay open)", err)
		}
		if rej := resp.GetMarkRejected(); rej != nil {
			return rej
		}
		if resp.GetAssignmentChange() == nil {
			t.Fatalf("response = %v, want MarkRejected or AssignmentChange", resp)
		}
	}
}

// streamDrainToEOF half-closes the stream and collects every message until io.EOF.
func streamDrainToEOF(t *testing.T, stream coordv1.CoordinationService_ConnectClient) []*coordv1.ConnectResponse {
	t.Helper()
	if err := stream.CloseSend(); err != nil {
		t.Fatalf("CloseSend: %v", err)
	}
	var got []*coordv1.ConnectResponse
	for {
		resp, err := recvWithin(t, stream)
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatalf("Recv while draining: %v, want io.EOF", err)
		}
		got = append(got, resp)
	}
}

func streamUpsertedIDs(change *coordv1.AssignmentChange) []string {
	ids := make([]string, 0, len(change.GetUpserted()))
	for _, c := range change.GetUpserted() {
		ids = append(ids, c.GetSignalId())
	}
	return ids
}

func TestConnectPushesChanges(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	stream, _ := streamOpen(t, h, "tok-1")

	h.AddSignal(t, "sig-1")
	added := streamRecvChange(t, stream)
	if ids := streamUpsertedIDs(added); !slices.Contains(ids, "sig-1") {
		t.Fatalf("after add: Upserted = %v, want it to contain sig-1", ids)
	}
	if len(added.GetRemoved()) != 0 {
		t.Fatalf("after add: Removed = %v, want none", added.GetRemoved())
	}

	h.AddSignalWithCollection(t, "sig-1", map[string]any{
		"method":                harnessMethod,
		"poll_interval_seconds": float64(60),
	})
	updated := streamRecvChange(t, stream)
	if ids := streamUpsertedIDs(updated); !slices.Contains(ids, "sig-1") {
		t.Fatalf("after update: Upserted = %v, want it to contain sig-1", ids)
	}

	if err := h.Store.Delete("sig-1"); err != nil {
		t.Fatalf("Delete(sig-1): %v", err)
	}
	removed := streamRecvChange(t, stream)
	if got := removed.GetRemoved(); !slices.Equal(got, []string{"sig-1"}) {
		t.Fatalf("after delete: Removed = %v, want [sig-1]", got)
	}
	if len(removed.GetUpserted()) != 0 {
		t.Fatalf("after delete: Upserted = %v, want none", streamUpsertedIDs(removed))
	}
}

func TestConnectMarkAccepted(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	h.Clock.Advance(time.Hour)
	ts := h.Clock.Now().Add(-time.Minute)

	first, _ := streamOpen(t, h, "tok-1")
	h.AddSignal(t, "sig-1")
	streamRecvChange(t, first)

	sendRequest(t, first, markReportRequest("sig-1", eventMark(ts)))
	for _, resp := range streamDrainToEOF(t, first) {
		if rej := resp.GetMarkRejected(); rej != nil {
			t.Fatalf("accepted mark got MarkRejected{%q, %q}", rej.GetSignalId(), rej.GetReason())
		}
	}

	_, fa := streamOpen(t, h, "tok-1")
	c := controllersByID(fa)["sig-1"]
	if c == nil {
		t.Fatalf("FullAssignment on reconnect lacks sig-1")
	}
	assertTimestamp(t, "last_event_timestamp", c.GetHighWaterMark().GetLastEventTimestamp(), &ts)
}

func TestConnectMarkRejected(t *testing.T) {
	tests := []struct {
		name       string
		opts       []harnessOption
		signalID   string
		addFirst   bool
		wantReason string
	}{
		{name: "unknown signal", signalID: "ghost"},
		{
			name:       "store put error",
			opts:       []harnessOption{withPutError(errors.New("disk full"))},
			signalID:   "sig-1",
			addFirst:   true,
			wantReason: "disk full",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, map[string]string{"tok-1": "p1"}, tc.opts...)
			h.Clock.Advance(time.Hour)
			ts := h.Clock.Now().Add(-time.Minute)

			stream, _ := streamOpen(t, h, "tok-1")
			if tc.addFirst {
				h.AddSignal(t, tc.signalID)
				streamRecvChange(t, stream)
			}

			sendRequest(t, stream, markReportRequest(tc.signalID, eventMark(ts)))
			rej := streamRecvRejected(t, stream)
			if rej.GetSignalId() != tc.signalID {
				t.Fatalf("MarkRejected.signal_id = %q, want %q", rej.GetSignalId(), tc.signalID)
			}
			if rej.GetReason() == "" {
				t.Fatalf("MarkRejected.reason is empty")
			}
			if tc.wantReason != "" && !strings.Contains(rej.GetReason(), tc.wantReason) {
				t.Fatalf("MarkRejected.reason = %q, want it to contain %q", rej.GetReason(), tc.wantReason)
			}

			h.AddSignal(t, "sig-later")
			change := streamRecvChange(t, stream)
			if ids := streamUpsertedIDs(change); !slices.Contains(ids, "sig-later") {
				t.Fatalf("stream after rejection: Upserted = %v, want it to contain sig-later", ids)
			}
		})
	}
}

func TestConnectNonHolderRejected(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1", "tok-2": "p2"})
	h.Clock.Advance(time.Hour)
	ts := h.Clock.Now().Add(-time.Minute)

	s1, _ := streamOpen(t, h, "tok-1")
	h.AddSignal(t, "sig-1")
	streamRecvChange(t, s1)
	s2, _ := streamOpen(t, h, "tok-2")

	var nonHolder coordv1.CoordinationService_ConnectClient
	switch {
	case slices.Contains(h.Engine.Assignment("p1"), "sig-1"):
		nonHolder = s2
	case slices.Contains(h.Engine.Assignment("p2"), "sig-1"):
		nonHolder = s1
	default:
		t.Fatalf("no poller holds sig-1")
	}

	sendRequest(t, nonHolder, markReportRequest("sig-1", eventMark(ts)))
	rej := streamRecvRejected(t, nonHolder)
	if rej.GetSignalId() != "sig-1" {
		t.Fatalf("MarkRejected.signal_id = %q, want sig-1", rej.GetSignalId())
	}
	if rej.GetReason() == "" {
		t.Fatalf("MarkRejected.reason is empty")
	}
}

func TestConnectHeldMarksFirst(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	h.Clock.Advance(time.Hour)
	ts := h.Clock.Now().Add(-time.Minute)

	first, _ := streamOpen(t, h, "tok-1")
	h.AddSignal(t, "sig-1")
	streamRecvChange(t, first)
	streamDrainToEOF(t, first)

	second := h.Connect(t, "tok-1")
	sendRequest(t, second, helloRequest(streamMark("sig-1", ts), streamMark("ghost", ts)))

	var fa *coordv1.FullAssignment
	var rej *coordv1.MarkRejected
	for fa == nil || rej == nil {
		resp, err := recvWithin(t, second)
		if err != nil {
			t.Fatalf("Recv after Hello with held marks: %v", err)
		}
		switch {
		case resp.GetFullAssignment() != nil:
			if fa != nil {
				t.Fatalf("second FullAssignment received")
			}
			fa = resp.GetFullAssignment()
		case resp.GetMarkRejected() != nil:
			if rej != nil {
				t.Fatalf("unexpected second MarkRejected for %q", resp.GetMarkRejected().GetSignalId())
			}
			rej = resp.GetMarkRejected()
		default:
			t.Fatalf("response = %v, want FullAssignment or MarkRejected", resp)
		}
	}

	c := controllersByID(fa)["sig-1"]
	if c == nil {
		t.Fatalf("FullAssignment lacks sig-1, which p1 still holds within the grace period")
	}
	assertTimestamp(t, "last_event_timestamp", c.GetHighWaterMark().GetLastEventTimestamp(), &ts)

	if rej.GetSignalId() != "ghost" {
		t.Fatalf("MarkRejected.signal_id = %q, want ghost", rej.GetSignalId())
	}
	if rej.GetReason() == "" {
		t.Fatalf("MarkRejected.reason is empty")
	}
}

func TestConnectStreamEndGrace(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1", "tok-2": "p2"})

	s1, _ := streamOpen(t, h, "tok-1")
	for _, id := range []string{"sig-1", "sig-2", "sig-3", "sig-4"} {
		h.AddSignal(t, id)
	}
	s2, _ := streamOpen(t, h, "tok-2")

	p1Held := slices.Clone(h.Engine.Assignment("p1"))
	if len(p1Held) == 0 {
		t.Fatalf("p1 holds no signals after p2 connected; cannot test reassignment")
	}

	streamDrainToEOF(t, s1)

	h.Clock.Advance(assign.DefaultGracePeriod - streamTick)
	time.Sleep(50 * time.Millisecond)
	if got := h.Engine.Assignment("p1"); !slices.Equal(got, p1Held) {
		t.Fatalf("within grace: Assignment(p1) = %v, want unchanged %v", got, p1Held)
	}

	waitFor(t, "p2 to take over p1's signals", func() bool {
		h.Clock.Advance(streamTick)
		p2 := h.Engine.Assignment("p2")
		for _, id := range p1Held {
			if !slices.Contains(p2, id) {
				return false
			}
		}
		return true
	})
	if got := h.Engine.Assignment("p1"); len(got) != 0 {
		t.Fatalf("after grace: Assignment(p1) = %v, want none", got)
	}

	seen := map[string]bool{}
	for {
		missing := false
		for _, id := range p1Held {
			if !seen[id] {
				missing = true
			}
		}
		if !missing {
			break
		}
		for _, id := range streamUpsertedIDs(streamRecvChange(t, s2)) {
			seen[id] = true
		}
	}
}

func TestConnectNewerStreamWins(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1"})

	older, _ := streamOpen(t, h, "tok-1")
	newer, _ := streamOpen(t, h, "tok-1")

	for {
		_, err := recvWithin(t, older)
		if err != nil {
			break
		}
	}

	h.AddSignal(t, "sig-1")
	change := streamRecvChange(t, newer)
	if ids := streamUpsertedIDs(change); !slices.Contains(ids, "sig-1") {
		t.Fatalf("newer stream: Upserted = %v, want it to contain sig-1", ids)
	}

	for range 3 {
		h.Clock.Advance(assign.DefaultGracePeriod + streamTick)
		time.Sleep(20 * time.Millisecond)
	}
	if got := h.Engine.Assignment("p1"); !slices.Contains(got, "sig-1") {
		t.Fatalf("after grace: Assignment(p1) = %v, want sig-1 kept (older stream end must not disconnect p1)", got)
	}
}
