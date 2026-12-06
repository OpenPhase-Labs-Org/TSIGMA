package signals

// ASSUMPTIONS:
// - HighWaterMark gains the exported field LastEventSequence *uint64 (nil = no sequence).
// - Put and Get on a store built by NewCheckpointStore() with no options behave as today.
// - A zero sequence (pointer to 0) is a real value and is distinct from nil.

import (
	"math"
	"testing"
)

const markSeqSignalID = "sig-mark-seq"

func markSeqUint64(v uint64) *uint64 {
	return &v
}

func markSeqBase() HighWaterMark {
	ts := storeTestEpoch
	return HighWaterMark{
		LastFilename:       "events.dat",
		FilesHash:          "hash-1",
		LastEventTimestamp: &ts,
	}
}

func TestMarkSequenceRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		seq  uint64
	}{
		{name: "zero", seq: 0},
		{name: "one", seq: 1},
		{name: "typical", seq: 42},
		{name: "max", seq: math.MaxUint64},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewCheckpointStore()
			mark := markSeqBase()
			mark.LastEventSequence = markSeqUint64(tc.seq)
			if err := store.Put(markSeqSignalID, MethodHTTPPull, mark); err != nil {
				t.Fatalf("Put returned error: %v", err)
			}
			got, ok := store.Get(markSeqSignalID, MethodHTTPPull)
			if !ok {
				t.Fatalf("Get found no mark after Put")
			}
			if got.LastEventSequence == nil {
				t.Fatalf("LastEventSequence is nil after round trip, want %d", tc.seq)
			}
			if *got.LastEventSequence != tc.seq {
				t.Fatalf("LastEventSequence = %d, want %d", *got.LastEventSequence, tc.seq)
			}
			if got.LastEventTimestamp == nil || !got.LastEventTimestamp.Equal(storeTestEpoch) {
				t.Fatalf("LastEventTimestamp = %v, want %v", got.LastEventTimestamp, storeTestEpoch)
			}
		})
	}
}

func TestMarkSequenceNilStaysNil(t *testing.T) {
	store := NewCheckpointStore()
	mark := markSeqBase()
	if err := store.Put(markSeqSignalID, MethodHTTPPull, mark); err != nil {
		t.Fatalf("Put returned error: %v", err)
	}
	got, ok := store.Get(markSeqSignalID, MethodHTTPPull)
	if !ok {
		t.Fatalf("Get found no mark after Put")
	}
	if got.LastEventSequence != nil {
		t.Fatalf("LastEventSequence = %d, want nil when the source gives no sequence", *got.LastEventSequence)
	}
}

func TestMarkSequencePutCopies(t *testing.T) {
	store := NewCheckpointStore()
	mark := markSeqBase()
	seq := markSeqUint64(100)
	mark.LastEventSequence = seq
	if err := store.Put(markSeqSignalID, MethodHTTPPull, mark); err != nil {
		t.Fatalf("Put returned error: %v", err)
	}
	*seq = 999
	got, ok := store.Get(markSeqSignalID, MethodHTTPPull)
	if !ok {
		t.Fatalf("Get found no mark after Put")
	}
	if got.LastEventSequence == nil {
		t.Fatalf("LastEventSequence is nil, want 100")
	}
	if *got.LastEventSequence != 100 {
		t.Fatalf("changing the caller's value after Put changed the store: got %d, want 100", *got.LastEventSequence)
	}
	if got.LastEventSequence == seq {
		t.Fatalf("stored LastEventSequence shares the caller's pointer")
	}
}

func TestMarkSequenceGetCopies(t *testing.T) {
	store := NewCheckpointStore()
	mark := markSeqBase()
	mark.LastEventSequence = markSeqUint64(7)
	if err := store.Put(markSeqSignalID, MethodHTTPPull, mark); err != nil {
		t.Fatalf("Put returned error: %v", err)
	}
	first, ok := store.Get(markSeqSignalID, MethodHTTPPull)
	if !ok {
		t.Fatalf("Get found no mark after Put")
	}
	if first.LastEventSequence == nil {
		t.Fatalf("LastEventSequence is nil, want 7")
	}
	*first.LastEventSequence = 12345
	second, ok := store.Get(markSeqSignalID, MethodHTTPPull)
	if !ok {
		t.Fatalf("second Get found no mark")
	}
	if second.LastEventSequence == nil {
		t.Fatalf("LastEventSequence is nil on second Get, want 7")
	}
	if *second.LastEventSequence != 7 {
		t.Fatalf("changing the value returned by Get changed the store: got %d, want 7", *second.LastEventSequence)
	}
	if first.LastEventSequence == second.LastEventSequence {
		t.Fatalf("two Gets returned the same LastEventSequence pointer")
	}
}
