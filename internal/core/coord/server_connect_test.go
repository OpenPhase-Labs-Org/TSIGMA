package coord

// ASSUMPTIONS:
// - A stream without a valid "authorization: Bearer <token>" is ended with codes.Unauthenticated
//   before any message is sent to it.
// - A first message other than Hello (a MarkReport, or a request with no payload) ends the stream
//   with codes.FailedPrecondition.
// - The FullAssignment carries exactly the signals in Engine.Assignment(pollerID) for the poller the
//   token resolves to.
// - Endpoint.Config is the signal's collection block plus "host" taken from the
//   signal's IP address; keys absent from the block (e.g. username, password) are absent from the
//   Struct.
// - Collection keys "username", "password", "poll_interval_seconds" and "source_timezone" are as in
//   settled decision 3; defaults come from StoreOptions (300 s, America/New_York in the harness).
// - The stored mark is read with Policy.Mark(signalID, "http_pull"); a mark is stored through
//   Policy.Report while the poller holds the signal.
// - Closing the send side ends the server's stream; reconnecting with the same token without
//   advancing the fake clock leaves the poller holding the same signals.

import (
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

func TestConnectBadToken(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-p1": "p1"})
	h.AddSignalWithCollection(t, "sig-1", map[string]any{
		"method":   harnessMethod,
		"username": "admin",
		"password": "s3cret",
	})

	cases := []struct {
		name string
		kv   []string
	}{
		{name: "no metadata", kv: nil},
		{name: "unknown token", kv: []string{"authorization", "Bearer tok-unknown"}},
		{name: "empty bearer token", kv: []string{"authorization", "Bearer "}},
		{name: "token without bearer scheme", kv: []string{"authorization", "tok-p1"}},
		{name: "wrong scheme", kv: []string{"authorization", "Basic tok-p1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream := h.ConnectWithMetadata(t, tc.kv...)
			sendRequest(t, stream, helloRequest())
			resp, err := recvWithin(t, stream)
			if err == nil {
				t.Fatalf("got message %v on unauthenticated stream, want Unauthenticated", resp)
			}
			if got := status.Code(err); got != codes.Unauthenticated {
				t.Fatalf("status = %v (%v), want Unauthenticated", got, err)
			}
		})
	}
}

func TestConnectNeedsHelloFirst(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-p1": "p1"})
	h.AddSignal(t, "sig-1")

	cases := []struct {
		name string
		req  *methodv1.ConnectRequest
	}{
		{name: "mark report first", req: markReportRequest("sig-1")},
		{name: "empty request first", req: &methodv1.ConnectRequest{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream := h.Connect(t, "tok-p1")
			sendRequest(t, stream, tc.req)
			resp, err := recvWithin(t, stream)
			if err == nil {
				t.Fatalf("got message %v, want FailedPrecondition", resp)
			}
			if got := status.Code(err); got != codes.FailedPrecondition {
				t.Fatalf("status = %v (%v), want FailedPrecondition", got, err)
			}
		})
	}
}

func TestConnectHelloGetsFull(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-p1": "p1"})
	h.AddSignal(t, "sig-1")
	h.AddSignal(t, "sig-2")
	h.AddSignal(t, "sig-3")

	fa := helloAndAssignment(t, h.Connect(t, "tok-p1"))

	got := controllerIDs(fa)
	want := []string{"sig-1", "sig-2", "sig-3"}
	if !slices.Equal(got, want) {
		t.Fatalf("FullAssignment signals = %v, want %v", got, want)
	}
	if engine := h.Engine.Assignment("p1"); !slices.Equal(got, engine) {
		t.Fatalf("FullAssignment signals = %v, engine assignment for p1 = %v", got, engine)
	}
	for _, c := range fa.GetEndpoints() {
		fields := c.GetConfig().GetFields()
		if got := fields["method"].GetStringValue(); got != harnessMethod {
			t.Errorf("signal %s config method = %q, want %q", c.GetDeviceId(), got, harnessMethod)
		}
		if c.GetDeviceType() != methodv1.DeviceType_DEVICE_TYPE_CONTROLLER {
			t.Errorf("signal %s device type = %v, want controller", c.GetDeviceId(), c.GetDeviceType())
		}
		wantTimeout := time.Duration(fields["timeout_seconds"].GetNumberValue()) * time.Second
		if got := c.GetPollTimeout().AsDuration(); wantTimeout <= 0 || got != wantTimeout {
			t.Errorf("signal %s poll timeout = %v, want config timeout_seconds %v", c.GetDeviceId(), got, wantTimeout)
		}
	}
}

func TestConnectHelloEmpty(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-p1": "p1"})

	fa := helloAndAssignment(t, h.Connect(t, "tok-p1"))

	if n := len(fa.GetEndpoints()); n != 0 {
		t.Fatalf("FullAssignment has %d controllers, want 0", n)
	}
}

func TestConnectSendsConfig(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-p1": "p1"})
	h.AddSignalWithCollection(t, "sig-auth", map[string]any{
		"method":   harnessMethod,
		"username": "admin",
		"password": "s3cret",
	})
	h.AddSignal(t, "sig-plain")

	byID := controllersByID(helloAndAssignment(t, h.Connect(t, "tok-p1")))

	auth, ok := byID["sig-auth"]
	if !ok {
		t.Fatalf("sig-auth missing from FullAssignment")
	}
	fields := auth.GetConfig().GetFields()
	if got := fields["host"].GetStringValue(); got != harnessSignalIP {
		t.Errorf("config host = %q, want %q", got, harnessSignalIP)
	}
	if got := fields["method"].GetStringValue(); got != harnessMethod {
		t.Errorf("config method = %q, want %q", got, harnessMethod)
	}
	if got := fields["username"].GetStringValue(); got != "admin" {
		t.Errorf("config username = %q, want %q", got, "admin")
	}
	if got := fields["password"].GetStringValue(); got != "s3cret" {
		t.Errorf("config password = %q, want %q", got, "s3cret")
	}

	plain, ok := byID["sig-plain"]
	if !ok {
		t.Fatalf("sig-plain missing from FullAssignment")
	}
	plainFields := plain.GetConfig().GetFields()
	if got := plainFields["host"].GetStringValue(); got != harnessSignalIP {
		t.Errorf("plain config host = %q, want %q", got, harnessSignalIP)
	}
	for _, key := range []string{"username", "password"} {
		if _, present := plainFields[key]; present {
			t.Errorf("plain config carries %q, want it omitted when empty", key)
		}
	}
}

func TestConnectSendsIntervalAndZone(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-p1": "p1"})
	h.AddSignalWithCollection(t, "sig-explicit", map[string]any{
		"method":                harnessMethod,
		"poll_interval_seconds": 120,
		"source_timezone":       "America/Indiana/Indianapolis",
	})
	h.AddSignal(t, "sig-default")

	byID := controllersByID(helloAndAssignment(t, h.Connect(t, "tok-p1")))

	cases := []struct {
		id       string
		interval time.Duration
		tz       string
	}{
		{id: "sig-explicit", interval: 120 * time.Second, tz: "America/Indiana/Indianapolis"},
		{id: "sig-default", interval: harnessDefaultPollInterval, tz: harnessDefaultTimezone},
	}
	for _, tc := range cases {
		c, ok := byID[tc.id]
		if !ok {
			t.Fatalf("%s missing from FullAssignment", tc.id)
		}
		if c.GetPollInterval() == nil {
			t.Fatalf("%s poll interval is nil", tc.id)
		}
		if got := c.GetPollInterval().AsDuration(); got != tc.interval {
			t.Errorf("%s poll interval = %v, want %v", tc.id, got, tc.interval)
		}
		if got := c.GetSourceTimezone(); got != tc.tz {
			t.Errorf("%s source timezone = %q, want %q", tc.id, got, tc.tz)
		}
	}
}

func TestConnectNoStoredMark(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-p1": "p1"})
	h.AddSignal(t, "sig-1")

	byID := controllersByID(helloAndAssignment(t, h.Connect(t, "tok-p1")))

	c, ok := byID["sig-1"]
	if !ok {
		t.Fatalf("sig-1 missing from FullAssignment")
	}
	if c.GetHighWaterMark() != nil {
		t.Fatalf("high water mark = %v, want absent", c.GetHighWaterMark())
	}
}

func TestConnectSendsStoredMark(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-p1": "p1"})
	h.AddSignal(t, "sig-1")

	first := h.Connect(t, "tok-p1")
	if _, ok := controllersByID(helloAndAssignment(t, first))["sig-1"]; !ok {
		t.Fatalf("sig-1 missing from first FullAssignment")
	}

	eventTS := h.Clock.Now().Add(-time.Minute)
	mtime := h.Clock.Now().Add(-2 * time.Minute)
	accepted, err := h.Marks.Report("p1", "sig-1", harnessMethod, signals.HighWaterMark{
		LastFilename:       "ATSPM_20261204_1200.dat",
		LastFileMtime:      &mtime,
		FilesHash:          "hash-abc",
		LastEventTimestamp: &eventTS,
	})
	if err != nil || !accepted {
		t.Fatalf("Report = (%v, %v), want (true, nil)", accepted, err)
	}
	want, ok := h.Marks.Mark("sig-1", harnessMethod)
	if !ok {
		t.Fatalf("Mark(sig-1) absent after accepted report")
	}

	if err := first.CloseSend(); err != nil {
		t.Fatalf("CloseSend: %v", err)
	}
	for {
		_, err := recvWithin(t, first)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("first stream ended with %v, want a clean close", err)
		}
	}

	byID := controllersByID(helloAndAssignment(t, h.Connect(t, "tok-p1")))
	c, ok := byID["sig-1"]
	if !ok {
		t.Fatalf("sig-1 missing from FullAssignment after reconnect")
	}
	got := c.GetHighWaterMark()
	if got == nil {
		t.Fatalf("high water mark absent, want stored mark %+v", want)
	}
	if got.GetLastFilename() != want.LastFilename {
		t.Errorf("last filename = %q, want %q", got.GetLastFilename(), want.LastFilename)
	}
	if got.GetFilesHash() != want.FilesHash {
		t.Errorf("files hash = %q, want %q", got.GetFilesHash(), want.FilesHash)
	}
	assertTimestamp(t, "last file mtime", got.GetLastFileMtime(), want.LastFileMtime)
	assertTimestamp(t, "last event timestamp", got.GetLastEventTimestamp(), want.LastEventTimestamp)
	assertTimestamp(t, "last successful poll", got.GetLastSuccessfulPoll(), want.LastSuccessfulPoll)
}

func TestConnectOnlyOwnSignals(t *testing.T) {
	h := newHarness(t, map[string]string{"tok-p1": "p1", "tok-p2": "p2"})
	for _, id := range []string{"sig-1", "sig-2", "sig-3", "sig-4"} {
		h.AddSignalWithCollection(t, id, map[string]any{
			"method":   harnessMethod,
			"username": "user-" + id,
			"password": "pass-" + id,
		})
	}

	fa1 := helloAndAssignment(t, h.Connect(t, "tok-p1"))
	if n := len(fa1.GetEndpoints()); n != 4 {
		t.Fatalf("p1 FullAssignment has %d signals, want 4", n)
	}

	fa2 := helloAndAssignment(t, h.Connect(t, "tok-p2"))
	got := controllerIDs(fa2)
	if len(got) == 0 {
		t.Fatalf("p2 FullAssignment is empty, want its share of the signals")
	}
	if want := h.Engine.Assignment("p2"); !slices.Equal(got, want) {
		t.Fatalf("p2 FullAssignment signals = %v, engine assignment for p2 = %v", got, want)
	}
	p1Held := h.Engine.Assignment("p1")
	for _, c := range fa2.GetEndpoints() {
		id := c.GetDeviceId()
		if slices.Contains(p1Held, id) {
			t.Errorf("p2 received %s, which p1 holds", id)
		}
		if got := c.GetConfig().GetFields()["password"].GetStringValue(); got != "pass-"+id {
			t.Errorf("p2 config for %s carries password %q, want its own %q", id, got, "pass-"+id)
		}
	}
}

func assertTimestamp(t *testing.T, name string, got *timestamppb.Timestamp, want *time.Time) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s = %v, want absent", name, got.AsTime())
		}
		return
	}
	if got == nil {
		t.Errorf("%s absent, want %v", name, *want)
		return
	}
	if !got.AsTime().Equal(*want) {
		t.Errorf("%s = %v, want %v", name, got.AsTime(), *want)
	}
}
