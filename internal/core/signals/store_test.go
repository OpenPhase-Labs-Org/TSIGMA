package signals

// ASSUMPTIONS:
// - Package signals exports Signal, Store, StoreOptions, NewStore(StoreOptions) *Store.
// - StoreOptions fields: Clock clock.Clock, DefaultPollInterval time.Duration (zero -> 300s),
//   DefaultTimezone string (IANA), SubscriberBuffer int, Checkpoints *CheckpointStore (nil -> store makes its own).
// - Store methods: Upsert(Signal) error, Get(id string) (Signal, error), Delete(id string) error,
//   ParseCollection(Signal) (CollectionConfig, error), ListPollable() ([]Pollable, []Unpollable),
//   Subscribe() *Subscription, Checkpoints() *CheckpointStore.
// - Signal.Latitude / Longitude are *float64 (optional Decimal); UUID FKs are plain strings (empty = absent);
//   IPAddress is netip.Addr (zero value = absent); StartDate is *time.Time; Metadata is map[string]any.
// - Caller-supplied CreatedAt / UpdatedAt are ignored by Upsert; the store sets them from its clock.
// - Collection metadata numbers arrive JSON-decoded, i.e. as float64.
// - CollectionConfig fields: Method, Host, Port int, UseTLS bool, Path, TimeoutSeconds int, Decoder,
//   Username, Password, PollInterval time.Duration, SourceTimezone string.
// - A signal with no metadata["collection"] makes ParseCollection fail with ErrNoCollection.
// - Pollable{Signal Signal; Config CollectionConfig}; Unpollable{SignalID string; Reason Reason}.
// - Reason constants: ReasonDisabled, ReasonNoControllerType, ReasonUnknownControllerType,
//   ReasonNoCollection, ReasonInvalidCollection, ReasonNoAddress, ReasonBadTimezone.
// - Subscription: Events() <-chan ChangeEvent, Overflowed() bool, Close().
// - ChangeEvent{Kind ChangeKind; SignalID string}; kinds ChangeAdded, ChangeUpdated, ChangeRemoved.
// - CheckpointStore: NewCheckpointStore(opts ...CheckpointOption), WithPutError(error),
//   Get(signalID, method string) (HighWaterMark, bool), Put(signalID, method string, HighWaterMark) error.
// - HighWaterMark{LastFilename string; LastFileMtime *time.Time; FilesHash string;
//   LastEventTimestamp *time.Time; LastSuccessfulPoll *time.Time}.

import (
	"errors"
	"net/netip"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock"
)

type storeTestTimer struct {
	ch chan time.Time
}

func (t *storeTestTimer) C() <-chan time.Time { return t.ch }

func (t *storeTestTimer) Stop() bool { return true }

type storeTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *storeTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *storeTestClock) NewTimer(_ time.Duration) clock.Timer {
	return &storeTestTimer{ch: make(chan time.Time, 1)}
}

func (c *storeTestClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

var _ clock.Clock = (*storeTestClock)(nil)

var storeTestEpoch = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func newStoreTestClock() *storeTestClock {
	return &storeTestClock{now: storeTestEpoch}
}

func newStoreForTest(t *testing.T, clk clock.Clock, cps *CheckpointStore) *Store {
	t.Helper()
	return NewStore(StoreOptions{
		Clock:               clk,
		DefaultPollInterval: 300 * time.Second,
		DefaultTimezone:     "America/New_York",
		SubscriberBuffer:    16,
		Checkpoints:         cps,
	})
}

func storeTestSignal(id string) Signal {
	return Signal{
		SignalID:         id,
		PrimaryStreet:    "Peachtree St",
		ControllerTypeID: ControllerTypeMaxTime,
		IPAddress:        netip.MustParseAddr("10.0.0.5"),
		Enabled:          true,
		Metadata: map[string]any{
			"collection": map[string]any{
				"method":    "http_pull",
				"method_id": "maxtime",
			},
		},
	}
}

func storeTestRecv(t *testing.T, ch <-chan ChangeEvent) ChangeEvent {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for change event")
		return ChangeEvent{}
	}
}

func storeTestTimePtr(tm time.Time) *time.Time { return &tm }

func storeTestFloatPtr(f float64) *float64 { return &f }

func TestStoreUpsertGet(t *testing.T) {
	clk := newStoreTestClock()
	s := newStoreForTest(t, clk, nil)

	in := Signal{
		SignalID:         "1001",
		PrimaryStreet:    "Peachtree St",
		SecondaryStreet:  "10th St",
		Latitude:         storeTestFloatPtr(33.781),
		Longitude:        storeTestFloatPtr(-84.386),
		JurisdictionID:   "6f1c1b7e-0000-4000-8000-000000000001",
		RegionID:         "6f1c1b7e-0000-4000-8000-000000000002",
		CorridorID:       "6f1c1b7e-0000-4000-8000-000000000003",
		ControllerTypeID: "6f1c1b7e-0000-4000-8000-000000000004",
		IPAddress:        netip.MustParseAddr("10.1.2.3"),
		Note:             "test intersection",
		Metadata: map[string]any{
			"collection": map[string]any{"method": "http_pull"},
		},
		Enabled:   true,
		StartDate: storeTestTimePtr(time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)),
	}
	if err := s.Upsert(in); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	got, err := s.Get("1001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	want := in
	want.CreatedAt = storeTestEpoch
	want.UpdatedAt = storeTestEpoch
	if !got.CreatedAt.Equal(want.CreatedAt) || !got.UpdatedAt.Equal(want.UpdatedAt) {
		t.Fatalf("timestamps = (%v, %v), want (%v, %v)", got.CreatedAt, got.UpdatedAt, want.CreatedAt, want.UpdatedAt)
	}
	got.CreatedAt, got.UpdatedAt = want.CreatedAt, want.UpdatedAt
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Get = %+v, want %+v", got, want)
	}
}

func TestStoreGetUnknown(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)
	_, err := s.Get("missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get unknown err = %v, want ErrNotFound", err)
	}
}

func TestStoreUpsertTimestamps(t *testing.T) {
	clk := newStoreTestClock()
	s := newStoreForTest(t, clk, nil)

	if err := s.Upsert(storeTestSignal("1001")); err != nil {
		t.Fatalf("first Upsert: %v", err)
	}
	first, err := s.Get("1001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !first.CreatedAt.Equal(storeTestEpoch) || !first.UpdatedAt.Equal(storeTestEpoch) {
		t.Fatalf("after insert: created=%v updated=%v, want both %v", first.CreatedAt, first.UpdatedAt, storeTestEpoch)
	}

	clk.advance(time.Hour)
	later := storeTestEpoch.Add(time.Hour)
	again := storeTestSignal("1001")
	again.Note = "changed"
	again.CreatedAt = later.Add(24 * time.Hour)
	if err := s.Upsert(again); err != nil {
		t.Fatalf("second Upsert: %v", err)
	}
	second, err := s.Get("1001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !second.CreatedAt.Equal(storeTestEpoch) {
		t.Fatalf("created_at changed on update: got %v, want %v", second.CreatedAt, storeTestEpoch)
	}
	if !second.UpdatedAt.Equal(later) {
		t.Fatalf("updated_at = %v, want %v", second.UpdatedAt, later)
	}
	if second.Note != "changed" {
		t.Fatalf("Note = %q, want %q", second.Note, "changed")
	}
}

func TestStoreDeleteRemovesSignal(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)
	if err := s.Upsert(storeTestSignal("1001")); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := s.Delete("1001"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Get("1001"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete err = %v, want ErrNotFound", err)
	}
}

func TestStoreDeleteUnknown(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)
	if err := s.Delete("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete unknown err = %v, want ErrNotFound", err)
	}
}

func TestParseCollectionDefaults(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)
	cfg, err := s.ParseCollection(storeTestSignal("1001"))
	if err != nil {
		t.Fatalf("ParseCollection: %v", err)
	}
	want := CollectionConfig{
		Method:         "http_pull",
		Host:           "10.0.0.5",
		Port:           80,
		UseTLS:         false,
		Path:           "/v1/asclog/xml/full",
		TimeoutSeconds: 10,
		Decoder:        "",
		Username:       "",
		Password:       "",
		PollInterval:   300 * time.Second,
		SourceTimezone: "America/New_York",
		MethodID:       "maxtime",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("ParseCollection = %+v, want %+v", cfg, want)
	}
}

func TestParseCollectionExplicit(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)
	sig := storeTestSignal("1001")
	sig.Metadata = map[string]any{
		"collection": map[string]any{
			"method":                "http_pull",
			"port":                  float64(8443),
			"use_tls":               true,
			"path":                  "/custom/path",
			"timeout_seconds":       float64(30),
			"decoder":               "maxtime",
			"username":              "admin",
			"password":              "YOUR_PASSWORD",
			"poll_interval_seconds": float64(60),
			"source_timezone":       "America/Indiana/Indianapolis",
		},
	}
	cfg, err := s.ParseCollection(sig)
	if err != nil {
		t.Fatalf("ParseCollection: %v", err)
	}
	want := CollectionConfig{
		Method:         "http_pull",
		Host:           "10.0.0.5",
		Port:           8443,
		UseTLS:         true,
		Path:           "/custom/path",
		TimeoutSeconds: 30,
		Decoder:        "maxtime",
		Username:       "admin",
		Password:       "YOUR_PASSWORD",
		PollInterval:   60 * time.Second,
		SourceTimezone: "America/Indiana/Indianapolis",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("ParseCollection = %+v, want %+v", cfg, want)
	}
}

func TestParseCollectionHost(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)
	sig := storeTestSignal("1001")
	sig.IPAddress = netip.MustParseAddr("192.168.7.9")
	sig.Metadata = map[string]any{
		"collection": map[string]any{
			"method": "http_pull",
			"host":   "should-be-overwritten.example",
		},
	}
	cfg, err := s.ParseCollection(sig)
	if err != nil {
		t.Fatalf("ParseCollection: %v", err)
	}
	if cfg.Host != "192.168.7.9" {
		t.Fatalf("Host = %q, want %q", cfg.Host, "192.168.7.9")
	}
}

func TestParseCollectionIntervalDefault(t *testing.T) {
	custom := NewStore(StoreOptions{
		Clock:               newStoreTestClock(),
		DefaultPollInterval: 120 * time.Second,
		DefaultTimezone:     "America/Chicago",
		SubscriberBuffer:    4,
	})
	cfg, err := custom.ParseCollection(storeTestSignal("1001"))
	if err != nil {
		t.Fatalf("ParseCollection: %v", err)
	}
	if cfg.PollInterval != 120*time.Second {
		t.Fatalf("PollInterval = %v, want 120s", cfg.PollInterval)
	}
	if cfg.SourceTimezone != "America/Chicago" {
		t.Fatalf("SourceTimezone = %q, want America/Chicago", cfg.SourceTimezone)
	}

	unset := NewStore(StoreOptions{
		Clock:           newStoreTestClock(),
		DefaultTimezone: "America/New_York",
	})
	cfg, err = unset.ParseCollection(storeTestSignal("1001"))
	if err != nil {
		t.Fatalf("ParseCollection: %v", err)
	}
	if cfg.PollInterval != 300*time.Second {
		t.Fatalf("PollInterval with unset option = %v, want 300s", cfg.PollInterval)
	}
}

func TestParseCollectionNoBlock(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)
	sig := storeTestSignal("1001")
	sig.Metadata = map[string]any{}
	if _, err := s.ParseCollection(sig); !errors.Is(err, ErrNoCollection) {
		t.Fatalf("ParseCollection err = %v, want ErrNoCollection", err)
	}
}

func TestListPollableReasons(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)

	good := storeTestSignal("good")

	disabled := storeTestSignal("disabled")
	disabled.Enabled = false

	noCollection := storeTestSignal("no-collection")
	noCollection.Metadata = map[string]any{"other": "x"}

	nilMetadata := storeTestSignal("nil-metadata")
	nilMetadata.Metadata = nil

	noAddress := storeTestSignal("no-address")
	noAddress.IPAddress = netip.Addr{}

	badZone := storeTestSignal("bad-zone")
	badZone.Metadata = map[string]any{"collection": map[string]any{
		"method":          "http_pull",
		"source_timezone": "Not/AZone",
	}}

	for _, sig := range []Signal{good, disabled, noCollection, nilMetadata, noAddress, badZone} {
		if err := s.Upsert(sig); err != nil {
			t.Fatalf("Upsert %s: %v", sig.SignalID, err)
		}
	}

	pollable, unpollable := s.ListPollable()

	if len(pollable) != 1 {
		t.Fatalf("pollable count = %d, want 1: %+v", len(pollable), pollable)
	}
	if pollable[0].Signal.SignalID != "good" {
		t.Fatalf("pollable[0] = %q, want good", pollable[0].Signal.SignalID)
	}
	if pollable[0].Config.Host != "10.0.0.5" || pollable[0].Config.Method != "http_pull" {
		t.Fatalf("pollable config = %+v", pollable[0].Config)
	}

	wantReasons := map[string]Reason{
		"disabled":      ReasonDisabled,
		"no-collection": ReasonNoCollection,
		"nil-metadata":  ReasonNoCollection,
		"no-address":    ReasonNoAddress,
		"bad-zone":      ReasonBadTimezone,
	}
	gotReasons := make(map[string]Reason, len(unpollable))
	for _, u := range unpollable {
		if _, dup := gotReasons[u.SignalID]; dup {
			t.Fatalf("signal %q reported twice", u.SignalID)
		}
		gotReasons[u.SignalID] = u.Reason
	}
	if !reflect.DeepEqual(gotReasons, wantReasons) {
		t.Fatalf("unpollable reasons = %v, want %v", gotReasons, wantReasons)
	}
}

func TestSubscribeInOrder(t *testing.T) {
	s := newStoreForTest(t, newStoreTestClock(), nil)
	sub := s.Subscribe()
	defer sub.Close()

	if err := s.Upsert(storeTestSignal("a")); err != nil {
		t.Fatalf("Upsert a: %v", err)
	}
	if err := s.Upsert(storeTestSignal("b")); err != nil {
		t.Fatalf("Upsert b: %v", err)
	}
	if err := s.Upsert(storeTestSignal("a")); err != nil {
		t.Fatalf("Upsert a again: %v", err)
	}
	if err := s.Delete("b"); err != nil {
		t.Fatalf("Delete b: %v", err)
	}

	want := []ChangeEvent{
		{Kind: ChangeAdded, SignalID: "a"},
		{Kind: ChangeAdded, SignalID: "b"},
		{Kind: ChangeUpdated, SignalID: "a"},
		{Kind: ChangeRemoved, SignalID: "b"},
	}
	for i, w := range want {
		got := storeTestRecv(t, sub.Events())
		if got != w {
			t.Fatalf("event %d = %+v, want %+v", i, got, w)
		}
	}
	if sub.Overflowed() {
		t.Fatal("Overflowed = true, want false for a subscriber that kept up")
	}
}

func TestSubscribeSlowOverflows(t *testing.T) {
	s := NewStore(StoreOptions{
		Clock:               newStoreTestClock(),
		DefaultPollInterval: 300 * time.Second,
		DefaultTimezone:     "America/New_York",
		SubscriberBuffer:    2,
	})
	sub := s.Subscribe()
	defer sub.Close()

	done := make(chan error, 1)
	go func() {
		for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
			if err := s.Upsert(storeTestSignal(id)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Upsert: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("writers blocked on a slow subscriber")
	}

	if !sub.Overflowed() {
		t.Fatal("Overflowed = false, want true after exceeding the buffer")
	}
}

func TestCheckpointGetAbsent(t *testing.T) {
	cps := NewCheckpointStore()

	if _, ok := cps.Get("1001", "http_pull"); ok {
		t.Fatal("Get with nothing stored: ok = true, want false")
	}

	if err := cps.Put("1001", "http_pull", HighWaterMark{}); err != nil {
		t.Fatalf("Put zero mark: %v", err)
	}
	got, ok := cps.Get("1001", "http_pull")
	if !ok {
		t.Fatal("Get after Put of zero mark: ok = false, want true")
	}
	if !reflect.DeepEqual(got, HighWaterMark{}) {
		t.Fatalf("Get = %+v, want zero mark", got)
	}
}

func TestCheckpointPutThenGetByKey(t *testing.T) {
	cps := NewCheckpointStore()
	mark := HighWaterMark{
		LastFilename:       "log_0001.xml",
		LastFileMtime:      storeTestTimePtr(storeTestEpoch.Add(-time.Minute)),
		FilesHash:          "abc123",
		LastEventTimestamp: storeTestTimePtr(storeTestEpoch.Add(-30 * time.Second)),
		LastSuccessfulPoll: storeTestTimePtr(storeTestEpoch),
	}
	if err := cps.Put("1001", "http_pull", mark); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, ok := cps.Get("1001", "http_pull")
	if !ok {
		t.Fatal("Get: ok = false, want true")
	}
	if !reflect.DeepEqual(got, mark) {
		t.Fatalf("Get = %+v, want %+v", got, mark)
	}

	if _, ok := cps.Get("1001", "ftp_pull"); ok {
		t.Fatal("Get with other method: ok = true, want false")
	}
	if _, ok := cps.Get("1002", "http_pull"); ok {
		t.Fatal("Get with other signal: ok = true, want false")
	}

	newer := mark
	newer.LastFilename = "log_0002.xml"
	if err := cps.Put("1001", "http_pull", newer); err != nil {
		t.Fatalf("Put newer: %v", err)
	}
	got, _ = cps.Get("1001", "http_pull")
	if got.LastFilename != "log_0002.xml" {
		t.Fatalf("LastFilename after overwrite = %q, want log_0002.xml", got.LastFilename)
	}
}

func TestStoreDeleteCascades(t *testing.T) {
	cps := NewCheckpointStore()
	s := newStoreForTest(t, newStoreTestClock(), cps)
	if s.Checkpoints() != cps {
		t.Fatal("Checkpoints() did not return the configured checkpoint store")
	}

	for _, id := range []string{"1001", "1002"} {
		if err := s.Upsert(storeTestSignal(id)); err != nil {
			t.Fatalf("Upsert %s: %v", id, err)
		}
	}
	mark := HighWaterMark{LastFilename: "x"}
	for _, key := range [][2]string{{"1001", "http_pull"}, {"1001", "ftp_pull"}, {"1002", "http_pull"}} {
		if err := cps.Put(key[0], key[1], mark); err != nil {
			t.Fatalf("Put %v: %v", key, err)
		}
	}

	if err := s.Delete("1001"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if _, ok := cps.Get("1001", "http_pull"); ok {
		t.Fatal("checkpoint (1001, http_pull) survived signal delete")
	}
	if _, ok := cps.Get("1001", "ftp_pull"); ok {
		t.Fatal("checkpoint (1001, ftp_pull) survived signal delete")
	}
	if _, ok := cps.Get("1002", "http_pull"); !ok {
		t.Fatal("checkpoint (1002, http_pull) was removed by deleting another signal")
	}
}

func TestCheckpointPutError(t *testing.T) {
	boom := errors.New("disk full")
	cps := NewCheckpointStore(WithPutError(boom))

	err := cps.Put("1001", "http_pull", HighWaterMark{LastFilename: "x"})
	if !errors.Is(err, boom) {
		t.Fatalf("Put err = %v, want %v", err, boom)
	}
	if _, ok := cps.Get("1001", "http_pull"); ok {
		t.Fatal("failed Put stored a mark")
	}
}
