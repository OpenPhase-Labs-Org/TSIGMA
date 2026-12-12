package coord

// ASSUMPTIONS:
// - A signal added with AddSignal before streamOpen is assigned to the only poller (p1)
//   in the FullAssignment streamOpen returns, so no change message has to be received.
// - signals.HighWaterMark.LastEventTimestamp is a *time.Time (the checkpoint clones its
//   time pointers); LastEventSequence is a *uint64 (Phase Q).
// - Closing the send side of a stream and reading until io.EOF means the server has
//   finished that session and processed every request sent on it before the close;
//   streamDrainToEOF (server_stream_test.go) does this.
// - A mark report that is not later by time does not end the stream with an error; any
//   rejection response is discarded by streamDrainToEOF.
// - controllersByID(fa) returns a map keyed by signal ID whose values have
//   GetHighWaterMark(), as used in server_stream_test.go.

import (
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

// seqMark builds an event mark at ts carrying the given sequence.
func seqMark(ts time.Time, seq uint64) *methodv1.HighWaterMark {
	m := eventMark(ts)
	m.LastEventSequence = proto.Uint64(seq)
	return m
}

// seqStored returns the stored mark for sig-1, failing if none is stored.
func seqStored(t *testing.T, h *harness) signals.HighWaterMark {
	t.Helper()
	got, ok := h.Store.Checkpoints().Get("sig-1", harnessMethod)
	if !ok {
		t.Fatalf("no mark stored for sig-1/%s", harnessMethod)
	}
	return got
}

// seqStoredAt reports whether the stored mark for sig-1 has event time ts.
func seqStoredAt(h *harness, ts time.Time) bool {
	got, ok := h.Store.Checkpoints().Get("sig-1", harnessMethod)
	return ok && got.LastEventTimestamp != nil && got.LastEventTimestamp.Equal(ts)
}

func seqWantStored(t *testing.T, got signals.HighWaterMark, ts time.Time, want *uint64) {
	t.Helper()
	if got.LastEventTimestamp == nil || !got.LastEventTimestamp.Equal(ts) {
		t.Errorf("stored LastEventTimestamp = %v, want %v", got.LastEventTimestamp, ts)
	}
	switch {
	case want == nil && got.LastEventSequence != nil:
		t.Errorf("stored LastEventSequence = %d, want nil", *got.LastEventSequence)
	case want != nil && got.LastEventSequence == nil:
		t.Errorf("stored LastEventSequence = nil, want %d", *want)
	case want != nil && *got.LastEventSequence != *want:
		t.Errorf("stored LastEventSequence = %d, want %d", *got.LastEventSequence, *want)
	}
}

// seqSetup returns a harness with sig-1 assigned to p1 on an open stream.
func seqSetup(t *testing.T) (*harness, methodv1.MethodService_ConnectClient) {
	t.Helper()
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	h.Clock.Advance(time.Hour)
	h.AddSignal(t, "sig-1")
	stream, fa := streamOpen(t, h, "tok-1")
	if _, ok := controllersByID(fa)["sig-1"]; !ok {
		t.Fatalf("sig-1 not in first FullAssignment")
	}
	return h, stream
}

// A MarkReport whose mark has a sequence is stored with it.
func TestSequenceReportStored(t *testing.T) {
	h, stream := seqSetup(t)
	ts := h.Clock.Now().Add(-time.Minute)

	sendRequest(t, stream, markReportRequest("sig-1", seqMark(ts, 4242)))
	waitFor(t, "mark with sequence stored", func() bool { return seqStoredAt(h, ts) })

	seqWantStored(t, seqStored(t, h), ts, proto.Uint64(4242))
}

// A MarkReport whose mark has no sequence is stored with a nil sequence.
func TestSequenceReportAbsentNil(t *testing.T) {
	h, stream := seqSetup(t)
	ts := h.Clock.Now().Add(-time.Minute)

	sendRequest(t, stream, markReportRequest("sig-1", eventMark(ts)))
	waitFor(t, "mark without sequence stored", func() bool { return seqStoredAt(h, ts) })

	seqWantStored(t, seqStored(t, h), ts, nil)
}

// The FullAssignment carries the stored sequence, and leaves it absent when none is stored.
func TestSequenceInAssignment(t *testing.T) {
	cases := []struct {
		name string
		seq  *uint64
	}{
		{name: "with sequence", seq: proto.Uint64(77)},
		{name: "zero sequence", seq: proto.Uint64(0)},
		{name: "no sequence", seq: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, stream := seqSetup(t)
			ts := h.Clock.Now().Add(-time.Minute)
			m := eventMark(ts)
			if tc.seq != nil {
				m.LastEventSequence = proto.Uint64(*tc.seq)
			}

			sendRequest(t, stream, markReportRequest("sig-1", m))
			waitFor(t, "mark stored", func() bool { return seqStoredAt(h, ts) })
			streamDrainToEOF(t, stream)

			_, fa := streamOpen(t, h, "tok-1")
			ca, ok := controllersByID(fa)["sig-1"]
			if !ok {
				t.Fatalf("sig-1 not in FullAssignment after reconnect")
			}
			hwm := ca.GetHighWaterMark()
			if hwm == nil {
				t.Fatalf("FullAssignment high_water_mark for sig-1 is nil, want the stored mark")
			}
			if tc.seq == nil {
				if hwm.LastEventSequence != nil {
					t.Errorf("last_event_sequence = %d, want absent", hwm.GetLastEventSequence())
				}
				return
			}
			if hwm.LastEventSequence == nil {
				t.Fatalf("last_event_sequence absent, want %d", *tc.seq)
			}
			if got := hwm.GetLastEventSequence(); got != *tc.seq {
				t.Errorf("last_event_sequence = %d, want %d", got, *tc.seq)
			}
		})
	}
}

// A held mark in a Hello is stored with its sequence.
func TestSequenceHeldMarkStored(t *testing.T) {
	h, first := seqSetup(t)
	streamDrainToEOF(t, first)

	ts := h.Clock.Now().Add(-time.Minute)
	held := streamMark("sig-1", ts)
	if held.GetMark() == nil {
		t.Fatalf("streamMark returned a report without a mark")
	}
	held.GetMark().LastEventSequence = proto.Uint64(9001)

	stream := h.Connect(t, "tok-1")
	sendRequest(t, stream, helloRequest(held))
	waitFor(t, "held mark with sequence stored", func() bool { return seqStoredAt(h, ts) })

	seqWantStored(t, seqStored(t, h), ts, proto.Uint64(9001))
}

// A mark later by time is stored with its own sequence, even a lower one.
func TestSequenceLaterTimeWins(t *testing.T) {
	h, stream := seqSetup(t)
	now := h.Clock.Now()
	t1 := now.Add(-10 * time.Minute)
	t2 := now.Add(-5 * time.Minute)

	sendRequest(t, stream, markReportRequest("sig-1", seqMark(t1, 100)))
	waitFor(t, "first mark stored", func() bool { return seqStoredAt(h, t1) })

	sendRequest(t, stream, markReportRequest("sig-1", seqMark(t2, 5)))
	waitFor(t, "later mark stored", func() bool { return seqStoredAt(h, t2) })

	seqWantStored(t, seqStored(t, h), t2, proto.Uint64(5))
}

// A mark not later by time leaves the stored mark, sequence included, unchanged.
func TestSequenceNotLaterKept(t *testing.T) {
	cases := []struct {
		name   string
		offset time.Duration
		seq    *uint64
	}{
		{name: "earlier higher sequence", offset: -3 * time.Minute, seq: proto.Uint64(999)},
		{name: "equal time higher sequence", offset: 0, seq: proto.Uint64(999)},
		{name: "equal time no sequence", offset: 0, seq: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, stream := seqSetup(t)
			stored := h.Clock.Now().Add(-5 * time.Minute)

			sendRequest(t, stream, markReportRequest("sig-1", seqMark(stored, 50)))
			waitFor(t, "first mark stored", func() bool { return seqStoredAt(h, stored) })

			m := eventMark(stored.Add(tc.offset))
			if tc.seq != nil {
				m.LastEventSequence = proto.Uint64(*tc.seq)
			}
			sendRequest(t, stream, markReportRequest("sig-1", m))
			streamDrainToEOF(t, stream)

			seqWantStored(t, seqStored(t, h), stored, proto.Uint64(50))
		})
	}
}
