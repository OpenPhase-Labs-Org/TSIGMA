package coord

// ASSUMPTIONS:
// - h.Connect(t, token) opens a stream without sending anything; each test sends its own Hello.
// - helloAndAssignment and recvFullAssignment return the FullAssignment that controllerIDs accepts, and controllerIDs returns a sorted []string of signal ids.
// - The collection argument of h.AddSignalWithCollection is a map[string]any holding the signal's collection block, so "method" and "method_id" are keys in it, and re-adding an existing id upserts it.
// - h.Engine.Assignment(id) returns a slice or map whose len is the number of signals held by that instance.
// - waitFor(t, what, cond) takes cond as func() bool.
// - streamDrainToEOF(t, stream) waits until the core has ended the stream.
// - h.Clock.Advance moves the fake clock; the Server ticks the Pools on it every DefaultTickInterval.

import (
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/assign"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

// methodRecvEnd requires the stream's next receive to end it with an error,
// so no FullAssignment was sent.
func methodRecvEnd(t *testing.T, stream methodv1.MethodService_ConnectClient) error {
	t.Helper()
	resp, err := recvWithin(t, stream)
	if err == nil {
		t.Fatalf("recv: got %v, want the stream to end with an error", resp)
	}
	return err
}

func TestConnectNoMethodIDDenied(t *testing.T) {
	cases := []struct {
		name    string
		methods map[string]string
	}{
		{name: "absent", methods: map[string]string{"p-a": harnessMethodID}},
		{name: "empty value", methods: map[string]string{"p-a": harnessMethodID, "p-x": ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t,
				map[string]string{"tok-bound": "p-a", "tok-unbound": "p-x"},
				withPollerMethods(tc.methods))
			h.AddSignal(t, "sig-1")

			stream := h.Connect(t, "tok-unbound")
			sendRequest(t, stream, helloRequest())
			err := methodRecvEnd(t, stream)

			if got := status.Code(err); got != codes.PermissionDenied {
				t.Fatalf("code = %v, want %v (err %v)", got, codes.PermissionDenied, err)
			}
			if msg := status.Convert(err).Message(); !strings.Contains(msg, ErrNoMethod.Error()) {
				t.Fatalf("message = %q, want it to contain %q", msg, ErrNoMethod.Error())
			}
			if n := len(h.Engine.Assignment("p-x")); n != 0 {
				t.Fatalf("Assignment(p-x) has %d signals, want 0: the Pools must never be told", n)
			}
		})
	}
}

func TestConnectHelloMethodMismatchDenied(t *testing.T) {
	const token = "tok-secret-a"
	cases := []struct {
		name    string
		helloID string
	}{
		{name: "different", helloID: "m-other"},
		{name: "empty", helloID: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, map[string]string{token: "p-a"})
			h.AddSignal(t, "sig-1")

			stream := h.Connect(t, token)
			sendRequest(t, stream, helloRequestFor(tc.helloID))
			err := methodRecvEnd(t, stream)

			if got := status.Code(err); got != codes.PermissionDenied {
				t.Fatalf("code = %v, want %v (err %v)", got, codes.PermissionDenied, err)
			}
			msg := status.Convert(err).Message()
			if !strings.Contains(msg, ErrMethodMismatch.Error()) {
				t.Errorf("message = %q, want it to contain %q", msg, ErrMethodMismatch.Error())
			}
			if want := strconv.Quote(tc.helloID); !strings.Contains(msg, want) {
				t.Errorf("message = %q, want it to name the hello method id %s", msg, want)
			}
			if want := strconv.Quote(harnessMethodID); !strings.Contains(msg, want) {
				t.Errorf("message = %q, want it to name the bound method id %s", msg, want)
			}
			if strings.Contains(msg, token) {
				t.Errorf("message contains the token, it must never carry it")
			}
			if n := len(h.Engine.Assignment("p-a")); n != 0 {
				t.Fatalf("Assignment(p-a) has %d signals, want 0: the Pools must never be told", n)
			}
		})
	}
}

func TestConnectMatchingHelloJoinsMethodPool(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-a": "p-a"})
	h.AddSignal(t, "sig-1")

	fa := helloAndAssignment(t, h.Connect(t, "tok-a"))

	if got, want := controllerIDs(fa), []string{"sig-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("FullAssignment ids = %v, want %v", got, want)
	}
	waitFor(t, "p-a holds sig-1", func() bool { return len(h.Engine.Assignment("p-a")) == 1 })
}

func TestConnectSignalsPooledByMethodID(t *testing.T) {
	h := newHarness(t,
		map[string]string{"tok-a": "p-a", "tok-b": "p-b"},
		withPollerMethods(map[string]string{"p-a": harnessMethodID, "p-b": "m2"}))
	h.AddSignal(t, "sig-1")
	h.AddSignalWithCollection(t, "sig-2", map[string]any{"method": harnessMethod, "method_id": "m2"})

	streamA := h.Connect(t, "tok-a")
	faA := helloAndAssignment(t, streamA)
	if got, want := controllerIDs(faA), []string{"sig-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("p-a (%s) ids = %v, want %v", harnessMethodID, got, want)
	}

	streamB := h.Connect(t, "tok-b")
	sendRequest(t, streamB, helloRequestFor("m2"))
	faB := recvFullAssignment(t, streamB)
	if got, want := controllerIDs(faB), []string{"sig-2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("p-b (m2) ids = %v, want %v", got, want)
	}
}

func TestConnectMethodIDOverrideChangeMovesSignal(t *testing.T) {
	h := newHarness(t,
		map[string]string{"tok-a": "p-a", "tok-b": "p-b"},
		withPollerMethods(map[string]string{"p-a": harnessMethodID, "p-b": "m2"}))
	h.AddSignal(t, "sig-1")

	streamA := h.Connect(t, "tok-a")
	faA := helloAndAssignment(t, streamA)
	if got, want := controllerIDs(faA), []string{"sig-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("p-a ids = %v, want %v", got, want)
	}
	streamB := h.Connect(t, "tok-b")
	sendRequest(t, streamB, helloRequestFor("m2"))
	faB := recvFullAssignment(t, streamB)
	if got := controllerIDs(faB); len(got) != 0 {
		t.Fatalf("p-b ids = %v, want none", got)
	}

	h.AddSignalWithCollection(t, "sig-1", map[string]any{"method": harnessMethod, "method_id": "m2"})

	changeB := streamRecvChange(t, streamB)
	if ids := streamUpsertedIDs(changeB); !slices.Contains(ids, "sig-1") {
		t.Fatalf("p-b change upserts %v, want sig-1", ids)
	}
	changeA := streamRecvChange(t, streamA)
	if ids := streamUpsertedIDs(changeA); slices.Contains(ids, "sig-1") {
		t.Fatalf("p-a change upserts %v, want sig-1 removed not upserted", ids)
	}
	waitFor(t, "p-a no longer holds sig-1", func() bool { return len(h.Engine.Assignment("p-a")) == 0 })
	waitFor(t, "p-b holds sig-1", func() bool { return len(h.Engine.Assignment("p-b")) == 1 })
}

func TestConnectDisconnectNeverCrossesMethodIDs(t *testing.T) {
	h := newHarness(t,
		map[string]string{"tok-a": "p-a", "tok-b": "p-b"},
		withPollerMethods(map[string]string{"p-a": harnessMethodID, "p-b": "m2"}))
	h.AddSignal(t, "sig-1")

	streamA := h.Connect(t, "tok-a")
	faA := helloAndAssignment(t, streamA)
	if got, want := controllerIDs(faA), []string{"sig-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("p-a ids = %v, want %v", got, want)
	}
	streamB := h.Connect(t, "tok-b")
	sendRequest(t, streamB, helloRequestFor("m2"))
	faB := recvFullAssignment(t, streamB)
	if got := controllerIDs(faB); len(got) != 0 {
		t.Fatalf("p-b ids = %v, want none", got)
	}

	if err := streamA.CloseSend(); err != nil {
		t.Fatalf("close p-a stream: %v", err)
	}
	streamDrainToEOF(t, streamA)

	if n := len(h.Engine.Assignment("p-b")); n != 0 {
		t.Fatalf("Assignment(p-b) has %d signals after p-a left, want 0: signals never cross method ids", n)
	}

	waitFor(t, "sig-1 unassigned after p-a's grace period", func() bool {
		h.Clock.Advance(DefaultTickInterval)
		return slices.Contains(h.Engine.Unassigned(), "sig-1")
	})
	h.Clock.Advance(assign.DefaultGracePeriod)
	time.Sleep(50 * time.Millisecond)
	if n := len(h.Engine.Assignment("p-b")); n != 0 {
		t.Fatalf("Assignment(p-b) has %d signals after p-a's grace period, want 0", n)
	}
}

func TestConnectTypeWithoutMethodIDAssignsNobody(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-a": "p-a"})
	ct, err := h.Store.ControllerType(signals.ControllerTypeMaxTime)
	if err != nil {
		t.Fatalf("ControllerType: %v", err)
	}
	ct.MethodID = ""
	if err := h.Store.UpsertControllerType(ct); err != nil {
		t.Fatalf("UpsertControllerType: %v", err)
	}
	sig := signals.Signal{
		SignalID:         "sig-none",
		PrimaryStreet:    "Peachtree St",
		ControllerTypeID: signals.ControllerTypeMaxTime,
		Enabled:          true,
		IPAddress:        netip.MustParseAddr(harnessSignalIP),
		Metadata:         map[string]any{"collection": map[string]any{"method": harnessMethod}},
	}
	if err := h.Store.Upsert(sig); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	waitFor(t, "no_method_id config failure for sig-none", func() bool {
		st, ok := h.Store.Checkpoints().State("sig-none", harnessMethod)
		return ok && st.LastError == string(signals.ReasonNoMethodID) && st.LastErrorKind == signals.FailureConfig
	})
	fa := helloAndAssignment(t, h.Connect(t, "tok-a"))
	if got := controllerIDs(fa); len(got) != 0 {
		t.Fatalf("p-a ids = %v, want none: a signal without a method id is assigned to nobody", got)
	}
	st, _ := h.Store.Checkpoints().State("sig-none", harnessMethod)
	if st.ConsecutiveErrors != 1 {
		t.Fatalf("ConsecutiveErrors = %d, want 1: the config failure is recorded once", st.ConsecutiveErrors)
	}
}

func TestCheckPollerMethods(t *testing.T) {
	cases := []struct {
		name    string
		tokens  map[string]string
		methods map[string]string
		wantErr bool
		wantIDs string
	}{
		{name: "empty tokens nil methods", tokens: map[string]string{}, methods: nil},
		{name: "nil tokens", tokens: nil, methods: map[string]string{"p-a": "maxtime"}},
		{
			name:    "all bound",
			tokens:  map[string]string{"secret-1": "p-a", "secret-2": "p-b"},
			methods: map[string]string{"p-a": "maxtime", "p-b": "m2"},
		},
		{
			name:    "nil methods with tokens",
			tokens:  map[string]string{"secret-1": "p-a"},
			methods: nil,
			wantErr: true,
			wantIDs: "p-a",
		},
		{
			name:    "unbound named once sorted",
			tokens:  map[string]string{"secret-1": "p-b", "secret-2": "p-a", "secret-3": "p-a", "secret-4": "p-c"},
			methods: map[string]string{"p-c": "maxtime"},
			wantErr: true,
			wantIDs: "p-a, p-b",
		},
		{
			name:    "empty method id is unbound",
			tokens:  map[string]string{"secret-1": "p-a", "secret-2": "p-b"},
			methods: map[string]string{"p-a": "", "p-b": "maxtime"},
			wantErr: true,
			wantIDs: "p-a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckPollerMethods(tc.tokens, tc.methods)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("CheckPollerMethods = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("CheckPollerMethods = nil, want an error naming %q", tc.wantIDs)
			}
			if !errors.Is(err, ErrNoMethod) {
				t.Fatalf("error %v does not wrap ErrNoMethod", err)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantIDs) {
				t.Fatalf("error %q does not name %q", msg, tc.wantIDs)
			}
			for _, id := range strings.Split(tc.wantIDs, ", ") {
				if n := strings.Count(msg, id); n != 1 {
					t.Fatalf("error %q names %q %d times, want once", msg, id, n)
				}
			}
			for token := range tc.tokens {
				if strings.Contains(msg, token) {
					t.Fatalf("error contains a token, it must never carry one")
				}
			}
		})
	}
}
