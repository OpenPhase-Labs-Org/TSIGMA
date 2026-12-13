package coord

// ASSUMPTIONS:
// - controllersByID(fa) returns a map keyed by signal_id whose values are *methodv1.Endpoint.
// - With one poller connected (token "tok-1" -> "p1"), every signal added to the store is assigned to it.
// - Each h.AddSignalWithCollection after streamOpen yields an AssignmentChange that upserts that signal.

import (
	"testing"
	"time"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

// timeoutConfigSeconds reads "timeout_seconds" from a Endpoint's
// Config, failing the test when the field is absent.
func timeoutConfigSeconds(t *testing.T, ca *methodv1.Endpoint) float64 {
	t.Helper()
	if ca == nil {
		t.Fatal("Endpoint is nil")
	}
	v, ok := ca.GetConfig().GetFields()["timeout_seconds"]
	if !ok || v == nil {
		t.Fatalf("signal %q: Config has no \"timeout_seconds\" field; config = %v",
			ca.GetDeviceId(), ca.GetConfig())
	}
	return v.GetNumberValue()
}

// TestAssignmentSendsTimeout checks the FullAssignment: a signal without
// timeout_seconds gets the installation default, a signal that sets it keeps
// its own value.
func TestAssignmentSendsTimeout(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-1": "p1"})
	h.AddSignal(t, "sig-default")
	h.AddSignalWithCollection(t, "sig-own", map[string]any{
		"method":          "http_pull",
		"timeout_seconds": float64(30),
	})

	_, fa := streamOpen(t, h, "tok-1")
	byID := controllersByID(fa)

	cases := []struct {
		id   string
		want float64
	}{
		{id: "sig-default", want: float64(signals.DefaultPollTimeout / time.Second)},
		{id: "sig-own", want: 30},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			ca, ok := byID[tc.id]
			if !ok {
				t.Fatalf("FullAssignment has no controller %q", tc.id)
			}
			if got := timeoutConfigSeconds(t, ca); got != tc.want {
				t.Errorf("signal %q: timeout_seconds = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}

// TestAssignmentChangeTimeout checks AssignmentChange upserts carry
// timeout_seconds the same way: default when unset, own value when set.
func TestAssignmentChangeTimeout(t *testing.T) {
	cases := []struct {
		name       string
		id         string
		collection map[string]any
		want       float64
	}{
		{
			name:       "default",
			id:         "sig-new-default",
			collection: map[string]any{"method": "http_pull"},
			want:       float64(signals.DefaultPollTimeout / time.Second),
		},
		{
			name:       "own",
			id:         "sig-new-own",
			collection: map[string]any{"method": "http_pull", "timeout_seconds": float64(45)},
			want:       45,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, map[string]string{"tok-1": "p1"})
			stream, _ := streamOpen(t, h, "tok-1")

			h.AddSignalWithCollection(t, tc.id, tc.collection)
			change := streamRecvChange(t, stream)

			var found *methodv1.Endpoint
			for _, ca := range change.GetUpserted() {
				if ca.GetDeviceId() == tc.id {
					found = ca
				}
			}
			if found == nil {
				t.Fatalf("AssignmentChange does not upsert %q; upserted = %v",
					tc.id, streamUpsertedIDs(change))
			}
			if got := timeoutConfigSeconds(t, found); got != tc.want {
				t.Errorf("signal %q: timeout_seconds = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}
