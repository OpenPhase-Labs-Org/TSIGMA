package coord

// ASSUMPTIONS:
// - A client stream ends from the client side with CloseSend, after which the server ends it and
//   streamDrainToEOF returns (the grace test then advances the fake clock past the grace period).
// - The config block sent for a signal carries the effective "method" key, since the maxtime type
//   defaults include method http_pull.
// - (*assign.Pools).Assignment returns an empty slice for a poller that never connected.
// - CheckPollerTypes names each untyped poller id once, even when several tokens map to it.

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

const typeTestType = "testtype"

func typeTestAddSecondType(t *testing.T, h *harness) {
	t.Helper()
	err := h.Store.UpsertControllerType(signals.ControllerType{
		ID:          typeTestType,
		Description: "Test type",
		Defaults:    map[string]any{"method": "ftp_pull"},
	})
	if err != nil {
		t.Fatalf("UpsertControllerType(%q): %v", typeTestType, err)
	}
}

func TestConnectUntypedPollerDenied(t *testing.T) {
	h := newHarness(t,
		map[string]string{"tok-1": "p1", "tok-2": "p2"},
		withPollerTypes(map[string]string{"p1": signals.ControllerTypeMaxTime}),
	)
	h.AddSignal(t, "sig-1")

	stream := h.Connect(t, "tok-2")
	sendRequest(t, stream, helloRequest())
	_, err := recvWithin(t, stream)
	if err == nil {
		t.Fatal("recv for untyped poller: got nil error, want PermissionDenied")
	}
	if got := status.Code(err); got != codes.PermissionDenied {
		t.Fatalf("status code = %v, want %v (err %v)", got, codes.PermissionDenied, err)
	}
	if got := h.Engine.Assignment("p2"); len(got) != 0 {
		t.Fatalf("untyped poller p2 assignment = %v, want none", got)
	}
	if owner, ok := h.Engine.Owner("sig-1"); ok && owner == "p2" {
		t.Fatalf("sig-1 owner = %q, want not the untyped poller", owner)
	}
}

func TestConnectEmptyTypeDenied(t *testing.T) {
	h := newHarness(t,
		map[string]string{"tok-1": "p1", "tok-2": "p2"},
		withPollerTypes(map[string]string{"p1": signals.ControllerTypeMaxTime, "p2": ""}),
	)

	stream := h.Connect(t, "tok-2")
	sendRequest(t, stream, helloRequest())
	_, err := recvWithin(t, stream)
	if got := status.Code(err); got != codes.PermissionDenied {
		t.Fatalf("status code = %v, want %v (err %v)", got, codes.PermissionDenied, err)
	}
}

func TestConnectTypedPollerAccepted(t *testing.T) {
	h := newHarness(t,
		map[string]string{"tok-1": "p1", "tok-2": "p2"},
		withPollerTypes(map[string]string{"p1": signals.ControllerTypeMaxTime}),
	)
	h.AddSignal(t, "sig-1")

	_, fa := streamOpen(t, h, "tok-1")
	if got := controllerIDs(fa); !slices.Equal(got, []string{"sig-1"}) {
		t.Fatalf("p1 full assignment = %v, want [sig-1]", got)
	}
}

func TestConnectEachTypeOwnPool(t *testing.T) {
	h := newHarness(t,
		map[string]string{"tok-1": "p1", "tok-2": "p2"},
		withPollerTypes(map[string]string{"p1": signals.ControllerTypeMaxTime, "p2": typeTestType}),
	)
	typeTestAddSecondType(t, h)
	h.AddSignal(t, "sig-m1")
	h.AddSignal(t, "sig-m2")
	h.AddTypedSignal(t, "sig-x1", typeTestType, map[string]any{})
	h.AddTypedSignal(t, "sig-x2", typeTestType, map[string]any{})

	_, fa1 := streamOpen(t, h, "tok-1")
	_, fa2 := streamOpen(t, h, "tok-2")

	if got := controllerIDs(fa1); !slices.Equal(got, []string{"sig-m1", "sig-m2"}) {
		t.Fatalf("p1 (maxtime) full assignment = %v, want [sig-m1 sig-m2]", got)
	}
	if got := controllerIDs(fa2); !slices.Equal(got, []string{"sig-x1", "sig-x2"}) {
		t.Fatalf("p2 (%s) full assignment = %v, want [sig-x1 sig-x2]", typeTestType, got)
	}
	if got := h.Engine.Assignment("p1"); !slices.Equal(got, []string{"sig-m1", "sig-m2"}) {
		t.Fatalf("engine assignment p1 = %v, want [sig-m1 sig-m2]", got)
	}
	if got := h.Engine.Assignment("p2"); !slices.Equal(got, []string{"sig-x1", "sig-x2"}) {
		t.Fatalf("engine assignment p2 = %v, want [sig-x1 sig-x2]", got)
	}
}

func TestConnectTypeGraceNoCrossover(t *testing.T) {
	h := newHarness(t,
		map[string]string{"tok-1": "p1", "tok-2": "p2"},
		withPollerTypes(map[string]string{"p1": signals.ControllerTypeMaxTime, "p2": typeTestType}),
	)
	typeTestAddSecondType(t, h)
	h.AddSignal(t, "sig-m1")
	h.AddSignal(t, "sig-m2")
	h.AddTypedSignal(t, "sig-x1", typeTestType, map[string]any{})

	s1, fa1 := streamOpen(t, h, "tok-1")
	_, fa2 := streamOpen(t, h, "tok-2")
	if got := controllerIDs(fa1); !slices.Equal(got, []string{"sig-m1", "sig-m2"}) {
		t.Fatalf("p1 full assignment = %v, want [sig-m1 sig-m2]", got)
	}
	if got := controllerIDs(fa2); !slices.Equal(got, []string{"sig-x1"}) {
		t.Fatalf("p2 full assignment = %v, want [sig-x1]", got)
	}

	if err := s1.CloseSend(); err != nil {
		t.Fatalf("p1 CloseSend: %v", err)
	}
	streamDrainToEOF(t, s1)

	waitFor(t, "p1 signals unassigned after grace", func() bool {
		h.Clock.Advance(streamTick)
		un := h.Engine.Unassigned()
		return slices.Contains(un, "sig-m1") && slices.Contains(un, "sig-m2")
	})

	for _, id := range []string{"sig-m1", "sig-m2"} {
		if owner, ok := h.Engine.Owner(id); ok {
			t.Fatalf("%s owner = %q after p1 grace, want unassigned", id, owner)
		}
	}
	p2 := h.Engine.Assignment("p2")
	for _, id := range []string{"sig-m1", "sig-m2"} {
		if slices.Contains(p2, id) {
			t.Fatalf("p2 assignment %v holds maxtime signal %s, want none", p2, id)
		}
	}
	if !slices.Contains(p2, "sig-x1") {
		t.Fatalf("p2 assignment %v, want it to keep sig-x1", p2)
	}
}

func TestConnectTypeDefaultsConfig(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	h.AddSignalWithCollection(t, "sig-d", map[string]any{"method": "http_pull"})

	_, fa := streamOpen(t, h, "tok-1")
	ca, ok := controllersByID(fa)["sig-d"]
	if !ok {
		t.Fatalf("full assignment %v lacks sig-d", controllerIDs(fa))
	}
	cfg := ca.GetConfig().AsMap()
	want := map[string]any{
		"port":    float64(80),
		"path":    "/v1/asclog/xml/full",
		"use_tls": false,
		"format":  "xml",
	}
	for k, v := range want {
		got, present := cfg[k]
		if !present {
			t.Fatalf("config %v lacks %q, want %v", cfg, k, v)
		}
		if got != v {
			t.Fatalf("config[%q] = %#v, want %#v", k, got, v)
		}
	}
	for _, k := range []string{"host", "timeout_seconds"} {
		if _, present := cfg[k]; !present {
			t.Fatalf("config %v lacks %q", cfg, k)
		}
	}
}

func TestConnectTypeOnlyMethod(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	h.AddSignalWithCollection(t, "sig-t", map[string]any{})

	_, fa := streamOpen(t, h, "tok-1")
	ca, ok := controllersByID(fa)["sig-t"]
	if !ok {
		t.Fatalf("full assignment %v lacks sig-t (method only from its type)", controllerIDs(fa))
	}
	cfg := ca.GetConfig().AsMap()
	if got := cfg["method"]; got != "http_pull" {
		t.Fatalf("config[method] = %#v, want %q from the maxtime type", got, "http_pull")
	}
	if got := cfg["port"]; got != float64(80) {
		t.Fatalf("config[port] = %#v, want 80 from the maxtime type", got)
	}
}

func TestCheckPollerTypesAllTyped(t *testing.T) {
	tests := []struct {
		name   string
		tokens map[string]string
		types  map[string]string
	}{
		{name: "nil tokens", tokens: nil, types: nil},
		{name: "empty tokens", tokens: map[string]string{}, types: map[string]string{"p1": "maxtime"}},
		{
			name:   "all typed",
			tokens: map[string]string{"tok-1": "p1", "tok-2": "p2"},
			types:  map[string]string{"p1": "maxtime", "p2": "testtype"},
		},
		{
			name:   "extra types ignored",
			tokens: map[string]string{"tok-1": "p1"},
			types:  map[string]string{"p1": "maxtime", "p9": "testtype"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckPollerTypes(tc.tokens, tc.types); err != nil {
				t.Fatalf("CheckPollerTypes = %v, want nil", err)
			}
		})
	}
}

func TestCheckPollerTypesUntyped(t *testing.T) {
	tokens := map[string]string{
		"tok-a":  "poller-bravo",
		"tok-b":  "poller-alpha",
		"tok-c":  "poller-charlie",
		"tok-a2": "poller-bravo",
	}
	types := map[string]string{
		"poller-charlie": "maxtime",
		"poller-alpha":   "",
	}
	err := CheckPollerTypes(tokens, types)
	if err == nil {
		t.Fatal("CheckPollerTypes = nil, want an error")
	}
	if !errors.Is(err, ErrUntypedPoller) {
		t.Fatalf("CheckPollerTypes error %v does not wrap ErrUntypedPoller", err)
	}
	msg := err.Error()
	ia := strings.Index(msg, "poller-alpha")
	ib := strings.Index(msg, "poller-bravo")
	if ia < 0 || ib < 0 {
		t.Fatalf("error %q must name poller-alpha and poller-bravo", msg)
	}
	if ia > ib {
		t.Fatalf("error %q must name the untyped pollers sorted", msg)
	}
	if strings.Count(msg, "poller-bravo") != 1 {
		t.Fatalf("error %q must name poller-bravo once", msg)
	}
	if strings.Contains(msg, "poller-charlie") {
		t.Fatalf("error %q names the typed poller-charlie", msg)
	}
}

func TestCheckPollerTypesNilTypes(t *testing.T) {
	err := CheckPollerTypes(map[string]string{"tok-1": "p1"}, nil)
	if !errors.Is(err, ErrUntypedPoller) {
		t.Fatalf("CheckPollerTypes = %v, want ErrUntypedPoller", err)
	}
	if !strings.Contains(err.Error(), "p1") {
		t.Fatalf("error %q must name p1", err)
	}
}
