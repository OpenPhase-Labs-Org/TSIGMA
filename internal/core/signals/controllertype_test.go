package signals

// ASSUMPTIONS:
// - A store needs a default time zone (as newStoreForTest sets) or every
//   signal without its own zone is unpollable with bad_timezone.
// - A signal's own collection block lives at Metadata["collection"] as a
//   map[string]any.
// - CollectionConfig field names other than Method are not stated, so parsed
//   port/path values are checked by comparing whole CollectionConfig values
//   (reflect.DeepEqual) and by inspecting the EffectiveCollection map.
// - Numeric values in Defaults/EffectiveCollection are compared via fmt.Sprint
//   so the test does not depend on int vs float64 storage.
// - Reason values are compared to their wire strings via fmt.Sprint.

import (
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"testing"
)

func ctTestStore(t *testing.T) *Store {
	t.Helper()
	s := NewStore(StoreOptions{DefaultTimezone: "America/New_York"})
	if s == nil {
		t.Fatal("NewStore returned nil")
	}
	ct, err := s.ControllerType(ControllerTypeMaxTime)
	if err != nil {
		t.Fatalf("ControllerType(%s): %v", ControllerTypeMaxTime, err)
	}
	ct.MethodID = "maxtime"
	if err := s.UpsertControllerType(ct); err != nil {
		t.Fatalf("UpsertControllerType(%s): %v", ControllerTypeMaxTime, err)
	}
	return s
}

func ctTestSignal(id, typeID string, block map[string]any) Signal {
	sig := Signal{
		SignalID:         id,
		PrimaryStreet:    "Peachtree St",
		ControllerTypeID: typeID,
		IPAddress:        netip.MustParseAddr("10.0.0.1"),
		Enabled:          true,
	}
	if block != nil {
		sig.Metadata = map[string]any{"collection": block}
	}
	return sig
}

func ctUpsert(t *testing.T, s *Store, sig Signal) {
	t.Helper()
	if err := s.Upsert(sig); err != nil {
		t.Fatalf("Upsert(%s): %v", sig.SignalID, err)
	}
}

func ctUpsertType(t *testing.T, s *Store, ct ControllerType) {
	t.Helper()
	if err := s.UpsertControllerType(ct); err != nil {
		t.Fatalf("UpsertControllerType(%s): %v", ct.ID, err)
	}
}

func ctParse(t *testing.T, s *Store, sig Signal) CollectionConfig {
	t.Helper()
	cfg, err := s.ParseCollection(sig)
	if err != nil {
		t.Fatalf("ParseCollection(%s): %v", sig.SignalID, err)
	}
	return cfg
}

func ctEffective(t *testing.T, s *Store, sig Signal) map[string]any {
	t.Helper()
	eff, err := s.EffectiveCollection(sig)
	if err != nil {
		t.Fatalf("EffectiveCollection(%s): %v", sig.SignalID, err)
	}
	return eff
}

func ctReasons(t *testing.T, s *Store) (map[string]bool, map[string]string) {
	t.Helper()
	pollable, unpollable := s.ListPollable()
	ok := map[string]bool{}
	for _, p := range pollable {
		ok[p.Signal.SignalID] = true
	}
	reasons := map[string]string{}
	for _, u := range unpollable {
		reasons[u.SignalID] = fmt.Sprint(u.Reason)
	}
	return ok, reasons
}

func TestControllerTypeMaxTimeBuiltIn(t *testing.T) {
	if ControllerTypeMaxTime != "maxtime" {
		t.Fatalf("ControllerTypeMaxTime = %q, want maxtime", ControllerTypeMaxTime)
	}
	s := ctTestStore(t)
	ct, err := s.ControllerType(ControllerTypeMaxTime)
	if err != nil {
		t.Fatalf("ControllerType(maxtime): %v", err)
	}
	if ct.ID != ControllerTypeMaxTime {
		t.Errorf("ID = %q, want %q", ct.ID, ControllerTypeMaxTime)
	}
	if ct.Description != "Q-Free MaxTime" {
		t.Errorf("Description = %q, want %q", ct.Description, "Q-Free MaxTime")
	}
	want := map[string]string{
		"method":  "http_pull",
		"port":    "80",
		"path":    "/v1/asclog/xml/full",
		"use_tls": "false",
		"format":  "xml",
	}
	if len(ct.Defaults) != len(want) {
		t.Errorf("Defaults has %d keys, want %d: %v", len(ct.Defaults), len(want), ct.Defaults)
	}
	for k, v := range want {
		got, ok := ct.Defaults[k]
		if !ok {
			t.Errorf("Defaults missing %q", k)
			continue
		}
		if fmt.Sprint(got) != v {
			t.Errorf("Defaults[%q] = %v, want %s", k, got, v)
		}
	}
	if MethodHTTPPull != "http_pull" {
		t.Errorf("MethodHTTPPull = %q, want http_pull", MethodHTTPPull)
	}
}

func TestUpsertControllerTypeEmptyID(t *testing.T) {
	s := ctTestStore(t)
	err := s.UpsertControllerType(ControllerType{Description: "x", Defaults: map[string]any{"method": "ftp_pull"}})
	if !errors.Is(err, ErrInvalidControllerType) {
		t.Fatalf("err = %v, want ErrInvalidControllerType", err)
	}
}

func TestControllerTypeUnknownID(t *testing.T) {
	s := ctTestStore(t)
	_, err := s.ControllerType("no-such-type")
	if !errors.Is(err, ErrUnknownControllerType) {
		t.Fatalf("err = %v, want ErrUnknownControllerType", err)
	}
}

func TestControllerTypeRoundTrip(t *testing.T) {
	s := ctTestStore(t)
	in := ControllerType{
		ID:          "ftp-test",
		Description: "FTP test type",
		Defaults:    map[string]any{"method": "ftp_pull", "path": "/logs"},
	}
	ctUpsertType(t, s, in)
	got, err := s.ControllerType("ftp-test")
	if err != nil {
		t.Fatalf("ControllerType: %v", err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("got %+v, want %+v", got, in)
	}
}

func TestControllerTypeCopiesValues(t *testing.T) {
	s := ctTestStore(t)
	in := ControllerType{
		ID:          "copy-test",
		Description: "copy",
		Defaults:    map[string]any{"method": "ftp_pull", "path": "/a"},
	}
	ctUpsertType(t, s, in)

	in.Defaults["path"] = "/mutated-in"
	got, err := s.ControllerType("copy-test")
	if err != nil {
		t.Fatalf("ControllerType: %v", err)
	}
	if fmt.Sprint(got.Defaults["path"]) != "/a" {
		t.Fatalf("stored Defaults changed through caller map: path = %v", got.Defaults["path"])
	}

	got.Defaults["path"] = "/mutated-out"
	again, err := s.ControllerType("copy-test")
	if err != nil {
		t.Fatalf("ControllerType: %v", err)
	}
	if fmt.Sprint(again.Defaults["path"]) != "/a" {
		t.Fatalf("stored Defaults changed through returned map: path = %v", again.Defaults["path"])
	}

	builtIn, err := s.ControllerType(ControllerTypeMaxTime)
	if err != nil {
		t.Fatalf("ControllerType(maxtime): %v", err)
	}
	builtIn.Defaults["port"] = 9999
	fresh, err := s.ControllerType(ControllerTypeMaxTime)
	if err != nil {
		t.Fatalf("ControllerType(maxtime): %v", err)
	}
	if fmt.Sprint(fresh.Defaults["port"]) != "80" {
		t.Fatalf("built-in Defaults changed through returned map: port = %v", fresh.Defaults["port"])
	}
}

func TestEffectiveCollectionMerge(t *testing.T) {
	s := ctTestStore(t)
	sig := ctTestSignal("sig-merge", ControllerTypeMaxTime, map[string]any{"method": "http_pull", "port": 8080})
	eff := ctEffective(t, s, sig)
	want := map[string]string{
		"method":  "http_pull",
		"port":    "8080",
		"path":    "/v1/asclog/xml/full",
		"use_tls": "false",
		"format":  "xml",
	}
	for k, v := range want {
		got, ok := eff[k]
		if !ok {
			t.Errorf("effective block missing %q", k)
			continue
		}
		if fmt.Sprint(got) != v {
			t.Errorf("effective[%q] = %v, want %s", k, got, v)
		}
	}
}

func TestEffectiveCollectionIsCopy(t *testing.T) {
	s := ctTestStore(t)
	block := map[string]any{"method": "http_pull"}
	sig := ctTestSignal("sig-copy", ControllerTypeMaxTime, block)
	ctUpsert(t, s, sig)

	eff := ctEffective(t, s, sig)
	eff["port"] = 1234
	eff["method"] = "mutated"

	ct, err := s.ControllerType(ControllerTypeMaxTime)
	if err != nil {
		t.Fatalf("ControllerType: %v", err)
	}
	if fmt.Sprint(ct.Defaults["port"]) != "80" {
		t.Errorf("type Defaults changed through effective block: port = %v", ct.Defaults["port"])
	}
	if fmt.Sprint(block["method"]) != "http_pull" {
		t.Errorf("signal block changed through effective block: method = %v", block["method"])
	}
	again := ctEffective(t, s, sig)
	if fmt.Sprint(again["port"]) != "80" || fmt.Sprint(again["method"]) != "http_pull" {
		t.Errorf("second EffectiveCollection = %v, want port 80 method http_pull", again)
	}
}

func TestEffectiveCollectionTypeErrors(t *testing.T) {
	s := ctTestStore(t)
	block := map[string]any{"method": "http_pull"}
	cases := []struct {
		name   string
		typeID string
		want   error
	}{
		{"empty type", "", ErrNoControllerType},
		{"unknown type", "no-such-type", ErrUnknownControllerType},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig := ctTestSignal("sig-err", tc.typeID, block)
			if _, err := s.EffectiveCollection(sig); !errors.Is(err, tc.want) {
				t.Errorf("EffectiveCollection err = %v, want %v", err, tc.want)
			}
			if _, err := s.ParseCollection(sig); !errors.Is(err, tc.want) {
				t.Errorf("ParseCollection err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestParseCollectionUsesTypeDefaults(t *testing.T) {
	s := ctTestStore(t)
	short := ctParse(t, s, ctTestSignal("a", ControllerTypeMaxTime, map[string]any{"method": "http_pull"}))
	full := ctParse(t, s, ctTestSignal("b", ControllerTypeMaxTime, map[string]any{
		"method":  "http_pull",
		"port":    80,
		"path":    "/v1/asclog/xml/full",
		"use_tls": false,
	}))
	if !reflect.DeepEqual(short, full) {
		t.Fatalf("block {method} parsed as %+v, want same as explicit defaults %+v", short, full)
	}
	if short.Method != MethodHTTPPull {
		t.Errorf("Method = %q, want %q", short.Method, MethodHTTPPull)
	}

	port8080 := ctParse(t, s, ctTestSignal("c", ControllerTypeMaxTime, map[string]any{"method": "http_pull", "port": 8080}))
	full8080 := ctParse(t, s, ctTestSignal("d", ControllerTypeMaxTime, map[string]any{
		"method":  "http_pull",
		"port":    8080,
		"path":    "/v1/asclog/xml/full",
		"use_tls": false,
	}))
	if !reflect.DeepEqual(port8080, full8080) {
		t.Fatalf("block {method, port 8080} parsed as %+v, want %+v", port8080, full8080)
	}
	if reflect.DeepEqual(port8080, short) {
		t.Fatalf("signal port 8080 did not override type default port 80: %+v", port8080)
	}
}

func TestParseCollectionNoFallbacks(t *testing.T) {
	s := ctTestStore(t)
	ctUpsertType(t, s, ControllerType{
		ID:          "ftp-bare",
		Description: "bare ftp",
		Defaults:    map[string]any{"method": "ftp_pull"},
	})
	ctUpsertType(t, s, ControllerType{
		ID:          "ftp-http-like",
		Description: "ftp with maxtime-like port and path",
		Defaults: map[string]any{
			"method": "ftp_pull",
			"port":   80,
			"path":   "/v1/asclog/xml/full",
		},
	})
	block := map[string]any{"method": "ftp_pull"}
	bare := ctParse(t, s, ctTestSignal("bare", "ftp-bare", block))
	httpLike := ctParse(t, s, ctTestSignal("like", "ftp-http-like", block))
	if bare.Method != "ftp_pull" {
		t.Errorf("Method = %q, want ftp_pull", bare.Method)
	}
	if reflect.DeepEqual(bare, httpLike) {
		t.Fatalf("absent port/path fell back to built-in defaults: %+v", bare)
	}

	eff := ctEffective(t, s, ctTestSignal("bare", "ftp-bare", block))
	if _, ok := eff["port"]; ok {
		t.Errorf("effective block has port %v, want absent", eff["port"])
	}
	if _, ok := eff["path"]; ok {
		t.Errorf("effective block has path %v, want absent", eff["path"])
	}
}

func TestReasonConstantValues(t *testing.T) {
	if got := fmt.Sprint(ReasonNoControllerType); got != "no_controller_type" {
		t.Errorf("ReasonNoControllerType = %q, want no_controller_type", got)
	}
	if got := fmt.Sprint(ReasonUnknownControllerType); got != "unknown_controller_type" {
		t.Errorf("ReasonUnknownControllerType = %q, want unknown_controller_type", got)
	}
}

func TestListPollableTypeReasons(t *testing.T) {
	s := ctTestStore(t)
	ctUpsertType(t, s, ControllerType{
		ID:          "ftp-type",
		Description: "ftp test type",
		MethodID:    "ftp",
		Defaults:    map[string]any{"method": "ftp_pull"},
	})
	ctUpsertType(t, s, ControllerType{
		ID:          "no-method",
		Description: "type without a method",
		Defaults:    map[string]any{},
	})

	disabled := ctTestSignal("disabled", "", map[string]any{"method": "http_pull"})
	disabled.Enabled = false
	sigs := []Signal{
		disabled,
		ctTestSignal("notype", "", map[string]any{"method": "http_pull"}),
		ctTestSignal("unknowntype", "no-such-type", map[string]any{"method": "http_pull"}),
		ctTestSignal("noblock", ControllerTypeMaxTime, nil),
		ctTestSignal("ftp", "ftp-type", map[string]any{"method": "ftp_pull"}),
		ctTestSignal("maxtime", ControllerTypeMaxTime, map[string]any{"method": "http_pull"}),
		ctTestSignal("nomethod", "no-method", map[string]any{"port": 21}),
		ctTestSignal("emptymethod", ControllerTypeMaxTime, map[string]any{"method": ""}),
	}
	for _, sig := range sigs {
		ctUpsert(t, s, sig)
	}

	ok, reasons := ctReasons(t, s)
	for _, id := range []string{"ftp", "maxtime"} {
		if !ok[id] {
			t.Errorf("%s not pollable; reason %q", id, reasons[id])
		}
	}
	want := map[string]string{
		"disabled":    "disabled",
		"notype":      "no_controller_type",
		"unknowntype": "unknown_controller_type",
		"noblock":     "no_collection",
		"nomethod":    "invalid_collection",
		"emptymethod": "invalid_collection",
	}
	for id, r := range want {
		if ok[id] {
			t.Errorf("%s is pollable, want reason %s", id, r)
			continue
		}
		if reasons[id] != r {
			t.Errorf("%s reason = %q, want %q", id, reasons[id], r)
		}
	}
	if fmt.Sprint(ReasonDisabled) != "disabled" || fmt.Sprint(ReasonNoCollection) != "no_collection" ||
		fmt.Sprint(ReasonInvalidCollection) != "invalid_collection" {
		t.Errorf("existing reason constants changed: %v %v %v", ReasonDisabled, ReasonNoCollection, ReasonInvalidCollection)
	}
}

func TestUpsertControllerTypePublishesUpdated(t *testing.T) {
	s := ctTestStore(t)
	ctUpsert(t, s, ctTestSignal("b", ControllerTypeMaxTime, map[string]any{}))
	ctUpsert(t, s, ctTestSignal("a", ControllerTypeMaxTime, map[string]any{}))
	ctUpsertType(t, s, ControllerType{ID: "other", Description: "Other"})
	ctUpsert(t, s, ctTestSignal("c", "other", map[string]any{}))

	sub := s.Subscribe()
	defer sub.Close()
	ctUpsertType(t, s, ControllerType{ID: ControllerTypeMaxTime, Description: "Q-Free MaxTime"})

	want := []ChangeEvent{
		{Kind: ChangeUpdated, SignalID: "a"},
		{Kind: ChangeUpdated, SignalID: "b"},
	}
	for i, w := range want {
		select {
		case got := <-sub.Events():
			if got != w {
				t.Fatalf("event %d = %+v, want %+v", i, got, w)
			}
		default:
			t.Fatalf("event %d missing, want %+v", i, w)
		}
	}
	select {
	case got := <-sub.Events():
		t.Fatalf("unexpected event %+v; only the type's own signals change", got)
	default:
	}
}

func TestStoreCollectionMethod(t *testing.T) {
	s := ctTestStore(t)
	fromType := ctTestSignal("a", ControllerTypeMaxTime, map[string]any{"port": 8080})
	override := ctTestSignal("b", ControllerTypeMaxTime, map[string]any{"method": "ftp_pull"})
	unknown := ctTestSignal("c", "nope", map[string]any{"method": "ftp_pull"})
	untyped := ctTestSignal("d", "", map[string]any{"method": "ftp_pull"})
	noBlock := ctTestSignal("e", ControllerTypeMaxTime, nil)
	noBlock.Metadata = nil
	wrongType := ctTestSignal("f", ControllerTypeMaxTime, map[string]any{"method": 7})

	for _, tc := range []struct {
		name string
		sig  Signal
		want string
	}{
		{"method from type defaults", fromType, MethodHTTPPull},
		{"signal method wins", override, "ftp_pull"},
		{"unknown type falls back to own block", unknown, "ftp_pull"},
		{"no type falls back to own block", untyped, "ftp_pull"},
		{"no block", noBlock, ""},
		{"method not a string", wrongType, ""},
	} {
		if got := s.CollectionMethod(tc.sig); got != tc.want {
			t.Errorf("%s: CollectionMethod = %q, want %q", tc.name, got, tc.want)
		}
	}
}
