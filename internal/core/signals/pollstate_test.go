package signals

// ASSUMPTIONS:
// - Failure is a struct with fields SignalID string, Method string, Kind FailureKind, Reason string, At time.Time.
// - MaxFailuresPerSignal and FailureMaxAge are exported package-level constants (100 and 7*24h).
// - State reports ok=true for a key once Put, RecordSuccess or RecordFailure has stored anything for it.
// - storeTestSignal's collection block carries no timeout_seconds, so ParseCollection falls back to the store default.
// - NewStore accepts DefaultTimezone "UTC" as a valid installation zone.
// - A failure exactly FailureMaxAge older than the newest recorded At is kept ("none older than").
// - Failures for a signal with no history returns an empty (len 0) slice.

import (
	"errors"
	"testing"
	"time"
)

const pollStateMethod = MethodHTTPPull

func pollStateMark(name string) HighWaterMark {
	return HighWaterMark{LastFilename: name}
}

func pollStatePut(t *testing.T, cps *CheckpointStore, signalID string, mark HighWaterMark) {
	t.Helper()
	if err := cps.Put(signalID, pollStateMethod, mark); err != nil {
		t.Fatalf("Put(%q): unexpected error: %v", signalID, err)
	}
}

func pollStateMustState(t *testing.T, cps *CheckpointStore, signalID string) PollState {
	t.Helper()
	st, ok := cps.State(signalID, pollStateMethod)
	if !ok {
		t.Fatalf("State(%q, %q): ok=false, want a stored poll state", signalID, pollStateMethod)
	}
	return st
}

// The installation poll timeout defaults to 10 s when StoreOptions leaves it zero.
func TestStorePollTimeoutDefault(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)
	cfg, err := s.ParseCollection(storeTestSignal("s1"))
	if err != nil {
		t.Fatalf("ParseCollection: unexpected error: %v", err)
	}
	if cfg.TimeoutSeconds != 10 {
		t.Fatalf("TimeoutSeconds = %d, want 10 (zero DefaultPollTimeout -> 10 s)", cfg.TimeoutSeconds)
	}
}

// A non-zero StoreOptions.DefaultPollTimeout is used when timeout_seconds is absent.
func TestStorePollTimeoutOption(t *testing.T) {
	s := NewStore(StoreOptions{
		Clock:              newStoreTestClock(),
		DefaultTimezone:    "UTC",
		DefaultPollTimeout: 25 * time.Second,
	})
	cfg, err := s.ParseCollection(storeTestSignal("s1"))
	if err != nil {
		t.Fatalf("ParseCollection: unexpected error: %v", err)
	}
	if cfg.TimeoutSeconds != 25 {
		t.Fatalf("TimeoutSeconds = %d, want 25 from DefaultPollTimeout", cfg.TimeoutSeconds)
	}
}

func TestFailureKindValues(t *testing.T) {
	if string(FailurePoll) != "poll" {
		t.Fatalf("FailurePoll = %q, want %q", FailurePoll, "poll")
	}
	if string(FailureConfig) != "config" {
		t.Fatalf("FailureConfig = %q, want %q", FailureConfig, "config")
	}
}

func TestPollStateAbsent(t *testing.T) {
	cps := NewCheckpointStore()
	if st, ok := cps.State("nope", pollStateMethod); ok {
		t.Fatalf("State on empty store: ok=true, state=%+v; want ok=false", st)
	}
}

// Put stores the mark in PollState.Mark and Get returns that same mark.
func TestPollStateHoldsMark(t *testing.T) {
	cps := NewCheckpointStore()
	pollStatePut(t, cps, "s1", pollStateMark("f1.dat"))

	st := pollStateMustState(t, cps, "s1")
	if st.Mark.LastFilename != "f1.dat" {
		t.Fatalf("State.Mark.LastFilename = %q, want %q", st.Mark.LastFilename, "f1.dat")
	}
	if st.ConsecutiveErrors != 0 || st.ConsecutiveSilentCycles != 0 || st.LastError != "" || st.LastErrorTime != nil {
		t.Fatalf("fresh state after Put = %+v, want zero counters and no error", st)
	}
	got, ok := cps.Get("s1", pollStateMethod)
	if !ok || got.LastFilename != "f1.dat" {
		t.Fatalf("Get = (%+v, %v), want mark f1.dat", got, ok)
	}
	if _, ok := cps.State("s1", "other_method"); ok {
		t.Fatalf("State for another method: ok=true, want the key to include the method")
	}
}

func TestRecordFailureSetsError(t *testing.T) {
	cps := NewCheckpointStore()
	pollStatePut(t, cps, "s1", pollStateMark("f1.dat"))
	at := storeTestEpoch.Add(time.Minute)

	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "timeout", at)
	cps.RecordFailure("s1", pollStateMethod, FailureConfig, "bad host", at.Add(time.Minute))

	st := pollStateMustState(t, cps, "s1")
	if st.ConsecutiveErrors != 2 {
		t.Fatalf("ConsecutiveErrors = %d, want 2 after two failures", st.ConsecutiveErrors)
	}
	if st.LastError != "bad host" {
		t.Fatalf("LastError = %q, want %q", st.LastError, "bad host")
	}
	if st.LastErrorKind != FailureConfig {
		t.Fatalf("LastErrorKind = %q, want %q", st.LastErrorKind, FailureConfig)
	}
	if st.LastErrorTime == nil || !st.LastErrorTime.Equal(at.Add(time.Minute)) {
		t.Fatalf("LastErrorTime = %v, want %v", st.LastErrorTime, at.Add(time.Minute))
	}
	if st.Mark.LastFilename != "f1.dat" {
		t.Fatalf("Mark.LastFilename = %q, want failures to leave the mark alone", st.Mark.LastFilename)
	}
}

func TestRecordFailureAppendsHistory(t *testing.T) {
	cps := NewCheckpointStore()
	at := storeTestEpoch.Add(time.Minute)
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "timeout", at)

	got := cps.Failures("s1")
	if len(got) != 1 {
		t.Fatalf("Failures len = %d, want 1", len(got))
	}
	want := Failure{SignalID: "s1", Method: pollStateMethod, Kind: FailurePoll, Reason: "timeout", At: at}
	f := got[0]
	if f.SignalID != want.SignalID || f.Method != want.Method || f.Kind != want.Kind || f.Reason != want.Reason || !f.At.Equal(want.At) {
		t.Fatalf("Failures[0] = %+v, want %+v", f, want)
	}
	if other := cps.Failures("s2"); len(other) != 0 {
		t.Fatalf("Failures(s2) = %+v, want none: history is per signal", other)
	}
}

// RecordSuccess resets errors, counts silent cycles when not advanced, and keeps LastError.
func TestRecordSuccessCounters(t *testing.T) {
	cps := NewCheckpointStore()
	pollStatePut(t, cps, "s1", pollStateMark("f1.dat"))
	at := storeTestEpoch.Add(time.Minute)
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "timeout", at)
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "timeout", at.Add(time.Minute))

	cps.RecordSuccess("s1", pollStateMethod, false, at.Add(2*time.Minute))
	st := pollStateMustState(t, cps, "s1")
	if st.ConsecutiveErrors != 0 {
		t.Fatalf("ConsecutiveErrors = %d, want 0 after a success", st.ConsecutiveErrors)
	}
	if st.ConsecutiveSilentCycles != 1 {
		t.Fatalf("ConsecutiveSilentCycles = %d, want 1 after one non-advancing success", st.ConsecutiveSilentCycles)
	}
	if st.LastError != "timeout" || st.LastErrorKind != FailurePoll || st.LastErrorTime == nil {
		t.Fatalf("state = %+v, want LastError kept after success (it is the last error, not the current one)", st)
	}

	cps.RecordSuccess("s1", pollStateMethod, false, at.Add(3*time.Minute))
	if st = pollStateMustState(t, cps, "s1"); st.ConsecutiveSilentCycles != 2 {
		t.Fatalf("ConsecutiveSilentCycles = %d, want 2", st.ConsecutiveSilentCycles)
	}

	cps.RecordSuccess("s1", pollStateMethod, true, at.Add(4*time.Minute))
	st = pollStateMustState(t, cps, "s1")
	if st.ConsecutiveSilentCycles != 0 {
		t.Fatalf("ConsecutiveSilentCycles = %d, want 0 after an advancing success", st.ConsecutiveSilentCycles)
	}
	if st.LastError != "timeout" {
		t.Fatalf("LastError = %q, want %q kept", st.LastError, "timeout")
	}
	if len(cps.Failures("s1")) != 2 {
		t.Fatalf("Failures len = %d, want successes to leave history alone", len(cps.Failures("s1")))
	}
}

// Put records a mark without touching the poll counters.
func TestPutKeepsCounters(t *testing.T) {
	cps := NewCheckpointStore()
	pollStatePut(t, cps, "s1", pollStateMark("f1.dat"))
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "timeout", storeTestEpoch)
	pollStatePut(t, cps, "s1", pollStateMark("f2.dat"))

	st := pollStateMustState(t, cps, "s1")
	if st.Mark.LastFilename != "f2.dat" {
		t.Fatalf("Mark.LastFilename = %q, want f2.dat", st.Mark.LastFilename)
	}
	if st.ConsecutiveErrors != 1 || st.LastError != "timeout" {
		t.Fatalf("state = %+v, want Put to keep ConsecutiveErrors=1 and LastError", st)
	}
}

func TestFailuresNewestFirst(t *testing.T) {
	cps := NewCheckpointStore()
	for i, reason := range []string{"a", "b", "c"} {
		cps.RecordFailure("s1", pollStateMethod, FailurePoll, reason, storeTestEpoch.Add(time.Duration(i)*time.Minute))
	}
	got := cps.Failures("s1")
	want := []string{"c", "b", "a"}
	if len(got) != len(want) {
		t.Fatalf("Failures len = %d, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Reason != w {
			t.Fatalf("Failures[%d].Reason = %q, want %q (newest first)", i, got[i].Reason, w)
		}
	}
}

func TestFailuresTieNewest(t *testing.T) {
	cps := NewCheckpointStore()
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "first", storeTestEpoch)
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "second", storeTestEpoch)
	got := cps.Failures("s1")
	if len(got) != 2 {
		t.Fatalf("Failures len = %d, want 2", len(got))
	}
	if got[0].Reason != "second" || got[1].Reason != "first" {
		t.Fatalf("Failures reasons = %q, %q; want second, first (same At, newest recorded first)", got[0].Reason, got[1].Reason)
	}
}

func TestFailuresReturnsCopy(t *testing.T) {
	cps := NewCheckpointStore()
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "timeout", storeTestEpoch)
	got := cps.Failures("s1")
	got[0].Reason = "mutated"
	if again := cps.Failures("s1"); again[0].Reason != "timeout" {
		t.Fatalf("stored Reason = %q after caller mutation, want %q", again[0].Reason, "timeout")
	}
}

func TestStateReturnsCopy(t *testing.T) {
	cps := NewCheckpointStore()
	mtime := storeTestEpoch
	pollStatePut(t, cps, "s1", HighWaterMark{LastFilename: "f1.dat", LastFileMtime: storeTestTimePtr(mtime)})
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "timeout", storeTestEpoch.Add(time.Minute))

	st := pollStateMustState(t, cps, "s1")
	*st.LastErrorTime = st.LastErrorTime.Add(time.Hour)
	*st.Mark.LastFileMtime = st.Mark.LastFileMtime.Add(time.Hour)

	again := pollStateMustState(t, cps, "s1")
	if !again.LastErrorTime.Equal(storeTestEpoch.Add(time.Minute)) {
		t.Fatalf("stored LastErrorTime = %v after caller mutation, want unchanged", again.LastErrorTime)
	}
	if !again.Mark.LastFileMtime.Equal(mtime) {
		t.Fatalf("stored LastFileMtime = %v after caller mutation, want unchanged", again.Mark.LastFileMtime)
	}
}

func TestFailureHistoryDefaults(t *testing.T) {
	if MaxFailuresPerSignal != 100 {
		t.Fatalf("MaxFailuresPerSignal = %d, want 100", MaxFailuresPerSignal)
	}
	if FailureMaxAge != 7*24*time.Hour {
		t.Fatalf("FailureMaxAge = %v, want 7 days", FailureMaxAge)
	}
}

// With no option the store keeps at most 100 failures per signal, dropping the oldest.
func TestFailureHistoryDefaultCap(t *testing.T) {
	cps := NewCheckpointStore()
	for i := 0; i < 101; i++ {
		cps.RecordFailure("s1", pollStateMethod, FailurePoll, "timeout", storeTestEpoch.Add(time.Duration(i)*time.Second))
	}
	got := cps.Failures("s1")
	if len(got) != 100 {
		t.Fatalf("Failures len = %d, want 100 (default cap)", len(got))
	}
	if !got[len(got)-1].At.Equal(storeTestEpoch.Add(time.Second)) {
		t.Fatalf("oldest kept At = %v, want %v (the first failure dropped)", got[len(got)-1].At, storeTestEpoch.Add(time.Second))
	}
	if st := pollStateMustState(t, cps, "s1"); st.ConsecutiveErrors != 101 {
		t.Fatalf("ConsecutiveErrors = %d, want 101: the cap limits history, not the counter", st.ConsecutiveErrors)
	}
}

// With no option failures older than 7 days before the newest are dropped.
func TestFailureHistoryDefaultAge(t *testing.T) {
	cps := NewCheckpointStore()
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "old", storeTestEpoch)
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "new", storeTestEpoch.Add(7*24*time.Hour+time.Minute))
	got := cps.Failures("s1")
	if len(got) != 1 || got[0].Reason != "new" {
		t.Fatalf("Failures = %+v, want only the newest (older than 7 days dropped)", got)
	}
}

func TestFailureHistoryOptionCap(t *testing.T) {
	cps := NewCheckpointStore(WithFailureHistory(3, 24*time.Hour))
	for i, reason := range []string{"a", "b", "c", "d", "e"} {
		cps.RecordFailure("s1", pollStateMethod, FailurePoll, reason, storeTestEpoch.Add(time.Duration(i)*time.Minute))
	}
	cps.RecordFailure("s2", pollStateMethod, FailurePoll, "x", storeTestEpoch)

	got := cps.Failures("s1")
	want := []string{"e", "d", "c"}
	if len(got) != len(want) {
		t.Fatalf("Failures len = %d, want %d (cap 3)", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Reason != w {
			t.Fatalf("Failures[%d].Reason = %q, want %q", i, got[i].Reason, w)
		}
	}
	if other := cps.Failures("s2"); len(other) != 1 {
		t.Fatalf("Failures(s2) len = %d, want 1: the cap is per signal", len(other))
	}
}

// The age limit is measured from the newest At; an entry exactly maxAge older is kept.
func TestFailureHistoryOptionAge(t *testing.T) {
	cps := NewCheckpointStore(WithFailureHistory(100, time.Hour))
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "a", storeTestEpoch)
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "b", storeTestEpoch.Add(time.Hour))

	if got := cps.Failures("s1"); len(got) != 2 {
		t.Fatalf("Failures len = %d, want 2 (an entry exactly maxAge old is kept)", len(got))
	}

	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "c", storeTestEpoch.Add(time.Hour+time.Second))
	got := cps.Failures("s1")
	if len(got) != 2 || got[0].Reason != "c" || got[1].Reason != "b" {
		t.Fatalf("Failures = %+v, want [c b] (a is older than 1h before the newest)", got)
	}
}

func TestPutErrorStillFails(t *testing.T) {
	sentinel := errors.New("disk full")
	cps := NewCheckpointStore(WithPutError(sentinel), WithFailureHistory(5, time.Hour))
	err := cps.Put("s1", pollStateMethod, pollStateMark("f1.dat"))
	if !errors.Is(err, sentinel) {
		t.Fatalf("Put error = %v, want it to wrap the WithPutError sentinel", err)
	}
}

// Deleting a signal from the store clears its poll state and failure history.
func TestStoreDeleteClearsPollState(t *testing.T) {
	cps := NewCheckpointStore()
	s := newStoreForTest(t, newStoreTestClock(), cps)
	if err := s.Upsert(storeTestSignal("s1")); err != nil {
		t.Fatalf("Upsert(s1): unexpected error: %v", err)
	}
	if err := s.Upsert(storeTestSignal("s2")); err != nil {
		t.Fatalf("Upsert(s2): unexpected error: %v", err)
	}
	pollStatePut(t, cps, "s1", pollStateMark("f1.dat"))
	cps.RecordFailure("s1", pollStateMethod, FailurePoll, "timeout", storeTestEpoch)
	cps.RecordFailure("s2", pollStateMethod, FailureConfig, "bad host", storeTestEpoch)

	if err := s.Delete("s1"); err != nil {
		t.Fatalf("Delete(s1): unexpected error: %v", err)
	}
	if st, ok := cps.State("s1", pollStateMethod); ok {
		t.Fatalf("State(s1) after delete = %+v, want ok=false", st)
	}
	if got := cps.Failures("s1"); len(got) != 0 {
		t.Fatalf("Failures(s1) after delete = %+v, want none", got)
	}
	if got := cps.Failures("s2"); len(got) != 1 {
		t.Fatalf("Failures(s2) len = %d after deleting s1, want 1", len(got))
	}
}
