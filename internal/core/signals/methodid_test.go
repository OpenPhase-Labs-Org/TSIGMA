package signals

// ASSUMPTIONS:
// - midBareStore builds a store like ctTestStore but leaves the built-in maxtime method id empty.
// - Store.ControllerType(id) returns (ControllerType, error) and UpsertControllerType returns error ("check both errors").
// - Store.ParseCollection(sig) needs only the signal's controller type to exist, not the signal itself.
// - A signal whose collection block is empty is pollable under a type whose Defaults are the built-in maxtime Defaults.
// - ctReasons keys both maps by signal id, and reasons holds string(Reason) for unpollable signals.
// - UpsertControllerType publishes its ChangeUpdated events before it returns, sorted by signal id.
// - ListPollable's return shape is not stated, so Pollable.Config.MethodID is checked through ParseCollection
//   (whose cfg classify passes on unchanged) and pollability through ctReasons.
// - The timezone key name is not stated, so "no_method_id runs after bad_timezone" is not asserted directly;
//   ordering after invalid_collection is asserted instead.

import (
	"errors"
	"testing"
)

// midBareStore returns a store with ctTestStore's time zone whose built-in maxtime type keeps its
// empty method id.
func midBareStore(t *testing.T) *Store {
	t.Helper()
	s := NewStore(StoreOptions{DefaultTimezone: "America/New_York"})
	if s == nil {
		t.Fatal("NewStore returned nil")
	}
	return s
}

// midTypeFrom returns a new controller type with the given id and method id whose Defaults are a copy of the
// built-in maxtime type's Defaults, so its signals pass every collection check except the method id one.
func midTypeFrom(t *testing.T, s *Store, id, methodID string) ControllerType {
	t.Helper()
	base, err := s.ControllerType(ControllerTypeMaxTime)
	if err != nil {
		t.Fatalf("ControllerType(%q): %v", ControllerTypeMaxTime, err)
	}
	defaults := make(map[string]any, len(base.Defaults))
	for k, v := range base.Defaults {
		defaults[k] = v
	}
	return ControllerType{
		ID:          id,
		Description: "method id test type " + id,
		Defaults:    defaults,
		MethodID:    methodID,
	}
}

func TestReasonNoMethodIDValue(t *testing.T) {
	if ReasonNoMethodID != "no_method_id" {
		t.Fatalf("ReasonNoMethodID = %q, want %q", ReasonNoMethodID, "no_method_id")
	}
}

func TestControllerTypeMethodIDRoundTrip(t *testing.T) {
	s := ctTestStore(t)
	ct := midTypeFrom(t, s, "mid-type", "mid-poller")
	ctUpsertType(t, s, ct)

	got, err := s.ControllerType("mid-type")
	if err != nil {
		t.Fatalf("ControllerType(mid-type): %v", err)
	}
	if got.MethodID != "mid-poller" {
		t.Fatalf("MethodID = %q, want %q", got.MethodID, "mid-poller")
	}
}

func TestControllerTypeMethodIDRoundTripReplaces(t *testing.T) {
	s := ctTestStore(t)
	ctUpsertType(t, s, midTypeFrom(t, s, "mid-type", "first"))
	ctUpsertType(t, s, midTypeFrom(t, s, "mid-type", "second"))

	got, err := s.ControllerType("mid-type")
	if err != nil {
		t.Fatalf("ControllerType(mid-type): %v", err)
	}
	if got.MethodID != "second" {
		t.Fatalf("MethodID = %q, want %q", got.MethodID, "second")
	}
}

func TestControllerTypeMaxTimeBuiltInMethodIDEmpty(t *testing.T) {
	s := midBareStore(t)
	got, err := s.ControllerType(ControllerTypeMaxTime)
	if err != nil {
		t.Fatalf("ControllerType(%q): %v", ControllerTypeMaxTime, err)
	}
	if got.MethodID != "" {
		t.Fatalf("built-in maxtime MethodID = %q, want empty", got.MethodID)
	}
}

func TestParseCollectionMethodIDFromType(t *testing.T) {
	s := ctTestStore(t)
	cfg := ctParse(t, s, ctTestSignal("sig-1", ControllerTypeMaxTime, map[string]any{}))
	if cfg.MethodID != "maxtime" {
		t.Fatalf("MethodID = %q, want %q (from the type)", cfg.MethodID, "maxtime")
	}
}

func TestParseCollectionMethodIDOverride(t *testing.T) {
	s := ctTestStore(t)
	sig := ctTestSignal("sig-1", ControllerTypeMaxTime, map[string]any{"method_id": "other-poller"})
	cfg := ctParse(t, s, sig)
	if cfg.MethodID != "other-poller" {
		t.Fatalf("MethodID = %q, want %q (from the override)", cfg.MethodID, "other-poller")
	}
}

func TestParseCollectionMethodIDEmptyOverrideFallsBack(t *testing.T) {
	s := ctTestStore(t)
	sig := ctTestSignal("sig-1", ControllerTypeMaxTime, map[string]any{"method_id": ""})
	cfg := ctParse(t, s, sig)
	if cfg.MethodID != "maxtime" {
		t.Fatalf("MethodID = %q, want %q (empty override falls back to the type)", cfg.MethodID, "maxtime")
	}
}

func TestParseCollectionMethodIDOverrideOnEmptyType(t *testing.T) {
	s := midBareStore(t)
	sig := ctTestSignal("sig-1", ControllerTypeMaxTime, map[string]any{"method_id": "maxtime"})
	cfg, err := s.ParseCollection(sig)
	if err != nil {
		t.Fatalf("ParseCollection: %v", err)
	}
	if cfg.MethodID != "maxtime" {
		t.Fatalf("MethodID = %q, want %q", cfg.MethodID, "maxtime")
	}
}

func TestParseCollectionMethodIDEmptyEverywhere(t *testing.T) {
	s := midBareStore(t)
	cfg, err := s.ParseCollection(ctTestSignal("sig-1", ControllerTypeMaxTime, map[string]any{}))
	if err != nil {
		t.Fatalf("ParseCollection: %v", err)
	}
	if cfg.MethodID != "" {
		t.Fatalf("MethodID = %q, want empty", cfg.MethodID)
	}
}

func TestParseCollectionMethodIDNotString(t *testing.T) {
	cases := []struct {
		name  string
		value any
	}{
		{"int", 42},
		{"float", 1.5},
		{"bool", true},
		{"slice", []any{"maxtime"}},
		{"map", map[string]any{"id": "maxtime"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := ctTestStore(t)
			sig := ctTestSignal("sig-1", ControllerTypeMaxTime, map[string]any{"method_id": tc.value})
			_, err := s.ParseCollection(sig)
			if err == nil {
				t.Fatalf("ParseCollection with method_id %v: got nil error, want ErrInvalidCollection", tc.value)
			}
			if !errors.Is(err, ErrInvalidCollection) {
				t.Fatalf("ParseCollection error = %v, want ErrInvalidCollection", err)
			}
		})
	}
}

func TestListPollableMethodIDNotStringIsInvalidCollection(t *testing.T) {
	s := ctTestStore(t)
	ctUpsert(t, s, ctTestSignal("bad", ControllerTypeMaxTime, map[string]any{"method_id": 7}))
	ctUpsert(t, s, ctTestSignal("good", ControllerTypeMaxTime, map[string]any{}))

	pollable, reasons := ctReasons(t, s)
	if pollable["bad"] {
		t.Fatalf("signal bad is pollable, want unpollable")
	}
	if got := reasons["bad"]; got != string(ReasonInvalidCollection) {
		t.Fatalf("reason for bad = %q, want %q", got, ReasonInvalidCollection)
	}
	if !pollable["good"] {
		t.Fatalf("signal good is not pollable (reason %q), want pollable", reasons["good"])
	}
}

func TestListPollableNoMethodID(t *testing.T) {
	s := midBareStore(t)
	ctUpsert(t, s, ctTestSignal("none", ControllerTypeMaxTime, map[string]any{}))
	ctUpsert(t, s, ctTestSignal("empty", ControllerTypeMaxTime, map[string]any{"method_id": ""}))
	ctUpsert(t, s, ctTestSignal("override", ControllerTypeMaxTime, map[string]any{"method_id": "maxtime"}))

	pollable, reasons := ctReasons(t, s)
	for _, id := range []string{"none", "empty"} {
		if pollable[id] {
			t.Fatalf("signal %s is pollable, want unpollable", id)
		}
		if got := reasons[id]; got != string(ReasonNoMethodID) {
			t.Fatalf("reason for %s = %q, want %q", id, got, ReasonNoMethodID)
		}
	}
	if !pollable["override"] {
		t.Fatalf("signal override is not pollable (reason %q), want pollable", reasons["override"])
	}
}

func TestListPollableNoMethodIDCustomType(t *testing.T) {
	s := ctTestStore(t)
	ctUpsertType(t, s, midTypeFrom(t, s, "bare-type", ""))
	ctUpsertType(t, s, midTypeFrom(t, s, "named-type", "named-poller"))
	ctUpsert(t, s, ctTestSignal("bare", "bare-type", map[string]any{}))
	ctUpsert(t, s, ctTestSignal("named", "named-type", map[string]any{}))

	pollable, reasons := ctReasons(t, s)
	if pollable["bare"] {
		t.Fatalf("signal bare is pollable, want unpollable")
	}
	if got := reasons["bare"]; got != string(ReasonNoMethodID) {
		t.Fatalf("reason for bare = %q, want %q", got, ReasonNoMethodID)
	}
	if !pollable["named"] {
		t.Fatalf("signal named is not pollable (reason %q), want pollable", reasons["named"])
	}
}

func TestListPollableNoMethodIDRunsAfterInvalidCollection(t *testing.T) {
	s := midBareStore(t)
	ctUpsert(t, s, ctTestSignal("both", ControllerTypeMaxTime, map[string]any{"method_id": false}))

	pollable, reasons := ctReasons(t, s)
	if pollable["both"] {
		t.Fatalf("signal both is pollable, want unpollable")
	}
	if got := reasons["both"]; got != string(ReasonInvalidCollection) {
		t.Fatalf("reason for both = %q, want %q (invalid_collection is checked before no_method_id)",
			got, ReasonInvalidCollection)
	}
}

func TestMethodIDTwoSignalsOneTypeOneOverride(t *testing.T) {
	s := ctTestStore(t)
	ctUpsertType(t, s, midTypeFrom(t, s, "shared-type", "type-poller"))
	plain := ctTestSignal("plain", "shared-type", map[string]any{})
	over := ctTestSignal("over", "shared-type", map[string]any{"method_id": "override-poller"})
	ctUpsert(t, s, plain)
	ctUpsert(t, s, over)

	if got := ctParse(t, s, plain).MethodID; got != "type-poller" {
		t.Fatalf("plain MethodID = %q, want %q", got, "type-poller")
	}
	if got := ctParse(t, s, over).MethodID; got != "override-poller" {
		t.Fatalf("over MethodID = %q, want %q", got, "override-poller")
	}

	pollable, reasons := ctReasons(t, s)
	for _, id := range []string{"plain", "over"} {
		if !pollable[id] {
			t.Fatalf("signal %s is not pollable (reason %q), want pollable", id, reasons[id])
		}
	}
}

func TestMethodIDFollowsTypeUpsert(t *testing.T) {
	s := ctTestStore(t)
	ctUpsertType(t, s, midTypeFrom(t, s, "moving-type", "before"))
	sig := ctTestSignal("sig-1", "moving-type", map[string]any{})
	ctUpsert(t, s, sig)

	if got := ctParse(t, s, sig).MethodID; got != "before" {
		t.Fatalf("MethodID = %q, want %q", got, "before")
	}
	ctUpsertType(t, s, midTypeFrom(t, s, "moving-type", "after"))
	if got := ctParse(t, s, sig).MethodID; got != "after" {
		t.Fatalf("MethodID after type upsert = %q, want %q", got, "after")
	}
}

func TestUpsertControllerTypeMethodIDPublishesUpdated(t *testing.T) {
	s := ctTestStore(t)
	ctUpsertType(t, s, midTypeFrom(t, s, "pub-type", "old-poller"))
	ctUpsert(t, s, ctTestSignal("b", "pub-type", map[string]any{}))
	ctUpsert(t, s, ctTestSignal("a", "pub-type", map[string]any{}))
	ctUpsert(t, s, ctTestSignal("other", ControllerTypeMaxTime, map[string]any{}))

	sub := s.Subscribe()
	t.Cleanup(sub.Close)
	ctUpsertType(t, s, midTypeFrom(t, s, "pub-type", "new-poller"))

	for _, want := range []string{"a", "b"} {
		select {
		case ev := <-sub.Events():
			if ev.Kind != ChangeUpdated {
				t.Fatalf("event kind = %v, want ChangeUpdated", ev.Kind)
			}
			if ev.SignalID != want {
				t.Fatalf("event signal = %q, want %q", ev.SignalID, want)
			}
		default:
			t.Fatalf("no ChangeUpdated event for %q after method id change", want)
		}
	}
	select {
	case ev := <-sub.Events():
		t.Fatalf("unexpected extra event %v for %q", ev.Kind, ev.SignalID)
	default:
	}
}
