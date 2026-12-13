// ASSUMPTIONS:
// - maxtimetest.Event{ID, Stamp, Code, Param}: ID, Code and Param are numeric types that accept untyped integer constants; Stamp is a string in the layout "01-02-2006 15:04:05.0".
// - maxtimetest.Controller.SetStatus takes an int status code. SetHang and SetMalformed take either a bool or no argument; the test resolves which through an interface assertion and fails if neither matches.
// - maxtimetest.Controller.Port() is numeric (converted with float64 as in fetch_test.go); Requests() returns a slice.
// - clocktest.NewFake() returns a value that satisfies clock.Clock.
// - Fetcher{Client: &http.Client{}} with a zero Overlap is a usable fetcher for a poll without a mark.
// - The fake controller serves XML when no format is configured; with no events it serves a body that decodes to zero events.
// - An event with an unparseable Stamp is served by the fake and decodes to one Failure, not ErrMalformed.
// - The collector's batches for a handful of events equal bus.Build(signalID, events, limit) for any limit large enough to hold them in one batch.
// - The stream messages are read back in stream order with sequences 1..State.Msgs (nothing deleted).
// - A publish while the NATS server is down blocks until the Collect context ends and then fails.

package maxtime

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus/bustest"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/clock"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/clock/clocktest"
	openphasev1 "github.com/OpenPhase-Labs-Org/tsigma-sdk/gen/openphase/v1"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/poller"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/maxtime/maxtimetest"
)

const (
	ctStreamName = "TEST_EVENTS"
	ctSignalID   = "000013"
	ctTimezone   = "America/New_York"
)

// ctGoodEvents are two hand-made events, local New York time (EST, UTC-5),
// both before clocktest.Epoch (2026-12-04 12:00 UTC).
func ctGoodEvents() []maxtimetest.Event {
	return []maxtimetest.Event{
		{ID: 1, Stamp: "12-04-2026 06:59:57.0", Code: 1, Param: 2},
		{ID: 2, Stamp: "12-04-2026 06:59:58.5", Code: 82, Param: 5},
	}
}

// ctLoadNY loads the New York zone or fails the test.
func ctLoadNY(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(ctTimezone)
	if err != nil {
		t.Fatalf("LoadLocation(%q): %v", ctTimezone, err)
	}
	return loc
}

// ctGoodBusEvents is ctGoodEvents as the decoder should produce them.
func ctGoodBusEvents(t *testing.T) []bus.Event {
	t.Helper()
	loc := ctLoadNY(t)
	return []bus.Event{
		{Sequence: 1, Time: time.Date(2026, 12, 4, 6, 59, 57, 0, loc).UTC(), Code: 1, Param: 2},
		{Sequence: 2, Time: time.Date(2026, 12, 4, 6, 59, 58, 500_000_000, loc).UTC(), Code: 82, Param: 5},
	}
}

// ctGoodMark is the mark covering ctGoodEvents.
func ctGoodMark(t *testing.T) *methodv1.HighWaterMark {
	t.Helper()
	evs := ctGoodBusEvents(t)
	last := evs[len(evs)-1]
	return &methodv1.HighWaterMark{
		LastEventTimestamp: timestamppb.New(last.Time),
		LastEventSequence:  proto.Uint64(last.Sequence),
	}
}

// ctSink builds a JetStream sink naming the given NATS URLs.
func ctSink(t *testing.T, urls ...string) *methodv1.Sink {
	t.Helper()
	list := make([]any, 0, len(urls))
	for _, u := range urls {
		list = append(list, u)
	}
	conn, err := structpb.NewStruct(map[string]any{"urls": list})
	if err != nil {
		t.Fatalf("structpb.NewStruct: %v", err)
	}
	return &methodv1.Sink{Destination: &methodv1.Sink_Jetstream{Jetstream: &methodv1.JetStreamSink{Connection: conn}}}
}

// ctAssignment builds an http_pull assignment for the fake controller.
func ctAssignment(t *testing.T, c *maxtimetest.Controller, signalID string, mark *methodv1.HighWaterMark) *methodv1.Endpoint {
	t.Helper()
	cfg, err := structpb.NewStruct(map[string]any{
		"host": c.Host(),
		"port": float64(c.Port()),
		"path": maxtimetest.FullLogPath,
	})
	if err != nil {
		t.Fatalf("structpb.NewStruct: %v", err)
	}
	return &methodv1.Endpoint{
		DeviceId:       signalID,
		Config:         cfg,
		SourceTimezone: ctTimezone,
		HighWaterMark:  mark,
	}
}

// ctConnectJS connects to the server and creates the test stream as the core would.
func ctConnectJS(t *testing.T, url string) jetstream.JetStream {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("nats.Connect: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:     ctStreamName,
		Subjects: []string{bus.EventWildcard, bus.FailWildcard},
	}); err != nil {
		t.Fatalf("CreateOrUpdateStream: %v", err)
	}
	return js
}

// ctMsgs reads every message of the test stream, in stream order.
func ctMsgs(t *testing.T, js jetstream.JetStream) []*jetstream.RawStreamMsg {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, ctStreamName)
	if err != nil {
		t.Fatalf("js.Stream: %v", err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatalf("stream Info: %v", err)
	}
	n := info.State.Msgs
	msgs := make([]*jetstream.RawStreamMsg, 0, n)
	for seq := uint64(1); seq <= n; seq++ {
		m, err := s.GetMsg(ctx, seq)
		if err != nil {
			t.Fatalf("GetMsg(%d): %v", seq, err)
		}
		msgs = append(msgs, m)
	}
	return msgs
}

// ctSplit separates messages into event and failure subjects for a signal.
func ctSplit(t *testing.T, msgs []*jetstream.RawStreamMsg, signalID string) (events, fails []*jetstream.RawStreamMsg) {
	t.Helper()
	evSubj, err := bus.EventSubject(signalID)
	if err != nil {
		t.Fatalf("EventSubject: %v", err)
	}
	failSubj, err := bus.FailSubject(signalID)
	if err != nil {
		t.Fatalf("FailSubject: %v", err)
	}
	for _, m := range msgs {
		switch m.Subject {
		case evSubj:
			events = append(events, m)
		case failSubj:
			fails = append(fails, m)
		default:
			t.Errorf("unexpected subject %q", m.Subject)
		}
	}
	return events, fails
}

// ctBatches unmarshals every event message into a CompactEventBatch.
func ctBatches(t *testing.T, msgs []*jetstream.RawStreamMsg) []*openphasev1.CompactEventBatch {
	t.Helper()
	out := make([]*openphasev1.CompactEventBatch, 0, len(msgs))
	for _, m := range msgs {
		b := &openphasev1.CompactEventBatch{}
		if err := proto.Unmarshal(m.Data, b); err != nil {
			t.Fatalf("proto.Unmarshal: %v", err)
		}
		out = append(out, b)
	}
	return out
}

// ctEventCount sums the events in the batches.
func ctEventCount(batches []*openphasev1.CompactEventBatch) int {
	n := 0
	for _, b := range batches {
		n += len(b.GetEvents())
	}
	return n
}

// ctCheckProvenance checks the three provenance headers and that no other version header is present.
func ctCheckProvenance(t *testing.T, m *jetstream.RawStreamMsg) {
	t.Helper()
	if got := m.Header.Get(bus.HeaderMethod); got != "http_pull" {
		t.Errorf("%s = %q, want %q", bus.HeaderMethod, got, "http_pull")
	}
	if got := m.Header.Get(bus.HeaderDecoder); got != "maxtime" {
		t.Errorf("%s = %q, want %q", bus.HeaderDecoder, got, "maxtime")
	}
	if got := m.Header.Values(bus.HeaderOpenPhaseVersion); len(got) != 1 || got[0] != "1.1.1" {
		t.Errorf("%s = %v, want [1.1.1]", bus.HeaderOpenPhaseVersion, got)
	}
	for k := range m.Header {
		if strings.Contains(strings.ToLower(k), "version") && k != bus.HeaderOpenPhaseVersion {
			t.Errorf("unexpected version header %q = %v", k, m.Header[k])
		}
	}
}

// ctPublisher builds the SDK publisher around a MaxTime Source; a nil clk
// leaves the publisher's own default.
func ctPublisher(clk clock.Clock) *poller.Publisher {
	return poller.NewPublisher(poller.PublisherOptions{
		Source:     Source{Fetcher: Fetcher{Client: &http.Client{}}},
		Provenance: Provenance,
		Clock:      clk,
	})
}

// ctNewCollector builds a publisher with a fake clock and registers Close.
func ctNewCollector(t *testing.T, clk clock.Clock) *poller.Publisher {
	t.Helper()
	col := ctPublisher(clk)
	t.Cleanup(func() {
		if err := col.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return col
}

type ctEnv struct {
	srv *bustest.Server
	js  jetstream.JetStream
	ctl *maxtimetest.Controller
	col *poller.Publisher
}

// ctSetup starts NATS, the stream, the fake controller and a collector using the sink.
func ctSetup(t *testing.T) *ctEnv {
	t.Helper()
	srv := bustest.Start(t)
	js := ctConnectJS(t, srv.URL())
	ctl := maxtimetest.New(t)
	col := ctNewCollector(t, clocktest.NewFake())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := col.UseSink(ctx, ctSink(t, srv.URL())); err != nil {
		t.Fatalf("UseSink: %v", err)
	}
	return &ctEnv{srv: srv, js: js, ctl: ctl, col: col}
}

// ctCollect runs one Collect under a generous timeout.
func ctCollect(t *testing.T, col *poller.Publisher, a *methodv1.Endpoint) (*methodv1.HighWaterMark, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return col.Collect(ctx, a)
}

// ctSetMalformed makes the fake serve a body that is neither XML nor JSON.
func ctSetMalformed(t *testing.T, c *maxtimetest.Controller) {
	t.Helper()
	switch m := any(c).(type) {
	case interface{ SetMalformed(bool) }:
		m.SetMalformed(true)
	case interface{ SetMalformed() }:
		m.SetMalformed()
	default:
		t.Fatal("maxtimetest.Controller has no usable SetMalformed")
	}
}

// ctSetHang makes the fake block until the request context ends.
func ctSetHang(t *testing.T, c *maxtimetest.Controller) {
	t.Helper()
	switch m := any(c).(type) {
	case interface{ SetHang(bool) }:
		m.SetHang(true)
	case interface{ SetHang() }:
		m.SetHang()
	default:
		t.Fatal("maxtimetest.Controller has no usable SetHang")
	}
}

func TestHeaderConstantValues(t *testing.T) {
	cases := map[string][2]string{
		"HeaderMethod":           {bus.HeaderMethod, "Tsigma-Method"},
		"HeaderDecoder":          {bus.HeaderDecoder, "Tsigma-Decoder"},
		"HeaderFailure":          {bus.HeaderFailure, "Tsigma-Failure"},
		"HeaderOpenPhaseVersion": {bus.HeaderOpenPhaseVersion, "OpenPhase-Version"},
		"OpenPhaseVersion":       {bus.OpenPhaseVersion, "1.1.1"},
	}
	for name, c := range cases {
		if c[0] != c[1] {
			t.Errorf("bus.%s = %q, want %q", name, c[0], c[1])
		}
	}
}

func TestCollectorCloseWithoutSink(t *testing.T) {
	col := ctPublisher(clocktest.NewFake())
	if err := col.Close(); err != nil {
		t.Fatalf("Close with no sink: %v", err)
	}
}

func TestCollectPublishesEvents(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	if _, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, ctSignalID, nil)); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	events, fails := ctSplit(t, ctMsgs(t, env.js), ctSignalID)
	if len(fails) != 0 {
		t.Errorf("got %d cel_fail messages, want 0", len(fails))
	}
	if len(events) != 1 {
		t.Fatalf("got %d event messages, want 1", len(events))
	}
	want, err := bus.Build(ctSignalID, ctGoodBusEvents(t), 1<<16)
	if err != nil {
		t.Fatalf("bus.Build: %v", err)
	}
	if len(want) != 1 {
		t.Fatalf("bus.Build gave %d batches, want 1", len(want))
	}
	got := ctBatches(t, events)
	if !proto.Equal(got[0], want[0]) {
		t.Errorf("batch = %v, want %v", got[0], want[0])
	}
}

func TestCollectLeadingZeroSubject(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	if _, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, "000013", nil)); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	msgs := ctMsgs(t, env.js)
	if len(msgs) == 0 {
		t.Fatal("nothing published")
	}
	for _, m := range msgs {
		if m.Subject != "cel.000013" {
			t.Errorf("subject = %q, want %q", m.Subject, "cel.000013")
		}
	}
}

func TestCollectHeadersOnEvents(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	if _, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, ctSignalID, nil)); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	msgs := ctMsgs(t, env.js)
	if len(msgs) == 0 {
		t.Fatal("nothing published")
	}
	for _, m := range msgs {
		ctCheckProvenance(t, m)
		if got := m.Header.Get(bus.HeaderFailure); got != "" {
			t.Errorf("event message has %s = %q", bus.HeaderFailure, got)
		}
	}
}

func TestCollectReturnsMark(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	got, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, ctSignalID, nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want := ctGoodMark(t)
	if !proto.Equal(got, want) {
		t.Errorf("mark = %v, want %v", got, want)
	}
}

func TestCollectNoEventsNilMark(t *testing.T) {
	env := ctSetup(t)
	got, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, ctSignalID, nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got != nil {
		t.Errorf("mark = %v, want nil", got)
	}
	if msgs := ctMsgs(t, env.js); len(msgs) != 0 {
		t.Errorf("published %d messages, want 0", len(msgs))
	}
}

func TestCollectNoEventsKeepsMark(t *testing.T) {
	env := ctSetup(t)
	mark := &methodv1.HighWaterMark{
		LastEventTimestamp: timestamppb.New(clocktest.Epoch.Add(-time.Hour)),
		LastEventSequence:  proto.Uint64(7),
	}
	in := proto.Clone(mark)
	got, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, ctSignalID, mark))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !proto.Equal(got, in) {
		t.Errorf("mark = %v, want unchanged %v", got, in)
	}
	if msgs := ctMsgs(t, env.js); len(msgs) != 0 {
		t.Errorf("published %d messages, want 0", len(msgs))
	}
}

func TestCollectMalformedToFail(t *testing.T) {
	env := ctSetup(t)
	ctSetMalformed(t, env.ctl)
	a := ctAssignment(t, env.ctl, ctSignalID, nil)

	fctx, fcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer fcancel()
	raw, err := (Fetcher{Client: &http.Client{}}).Fetch(fctx, a, clocktest.Epoch)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	got, err := ctCollect(t, env.col, a)
	if err == nil {
		t.Fatal("Collect on malformed body: want error, got nil")
	}
	if got != nil {
		t.Errorf("mark = %v, want nil", got)
	}
	events, fails := ctSplit(t, ctMsgs(t, env.js), ctSignalID)
	if len(events) != 0 {
		t.Errorf("got %d event messages, want 0", len(events))
	}
	if len(fails) != 1 {
		t.Fatalf("got %d cel_fail messages, want 1", len(fails))
	}
	if !bytes.Equal(fails[0].Data, raw) {
		t.Errorf("cel_fail data = %q, want raw body %q", fails[0].Data, raw)
	}
	if reason := fails[0].Header.Get(bus.HeaderFailure); reason == "" {
		t.Errorf("cel_fail message has no %s header", bus.HeaderFailure)
	}
	ctCheckProvenance(t, fails[0])
}

func TestCollectBadEventToFail(t *testing.T) {
	env := ctSetup(t)
	evs := append(ctGoodEvents(), maxtimetest.Event{ID: 3, Stamp: "not-a-stamp", Code: 1, Param: 1})
	env.ctl.Add(evs...)
	got, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, ctSignalID, nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if want := ctGoodMark(t); !proto.Equal(got, want) {
		t.Errorf("mark = %v, want %v", got, want)
	}
	events, fails := ctSplit(t, ctMsgs(t, env.js), ctSignalID)
	if len(fails) != 1 {
		t.Fatalf("got %d cel_fail messages, want 1", len(fails))
	}
	if len(fails[0].Data) == 0 {
		t.Error("cel_fail data is empty, want the raw event")
	}
	if reason := fails[0].Header.Get(bus.HeaderFailure); reason == "" {
		t.Errorf("cel_fail message has no %s header", bus.HeaderFailure)
	}
	ctCheckProvenance(t, fails[0])
	if n := ctEventCount(ctBatches(t, events)); n != 2 {
		t.Errorf("published %d good events, want 2", n)
	}
}

func TestCollectUnackedErrors(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	a := ctAssignment(t, env.ctl, ctSignalID, nil)
	env.srv.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := env.col.Collect(ctx, a)
	if err == nil {
		t.Fatal("Collect with server stopped: want error, got nil")
	}
	if got != nil {
		t.Errorf("mark = %v, want nil", got)
	}
}

func TestCollectStatusErrorNoPublish(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	env.ctl.SetStatus(http.StatusServiceUnavailable)
	got, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, ctSignalID, nil))
	if !errors.Is(err, ErrStatus) {
		t.Fatalf("Collect err = %v, want ErrStatus", err)
	}
	if got != nil {
		t.Errorf("mark = %v, want nil", got)
	}
	if msgs := ctMsgs(t, env.js); len(msgs) != 0 {
		t.Errorf("published %d messages, want 0", len(msgs))
	}
}

func TestCollectHangNoPublish(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	ctSetHang(t, env.ctl)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	got, err := env.col.Collect(ctx, ctAssignment(t, env.ctl, ctSignalID, nil))
	if err == nil {
		t.Fatal("Collect on hung controller: want error, got nil")
	}
	if got != nil {
		t.Errorf("mark = %v, want nil", got)
	}
	if msgs := ctMsgs(t, env.js); len(msgs) != 0 {
		t.Errorf("published %d messages, want 0", len(msgs))
	}
}

func TestCollectRepeatsPublished(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	a := ctAssignment(t, env.ctl, ctSignalID, nil)
	first, err := ctCollect(t, env.col, a)
	if err != nil {
		t.Fatalf("first Collect: %v", err)
	}
	second, err := ctCollect(t, env.col, a)
	if err != nil {
		t.Fatalf("second Collect: %v", err)
	}
	if !proto.Equal(first, second) {
		t.Errorf("marks differ: %v vs %v", first, second)
	}
	events, _ := ctSplit(t, ctMsgs(t, env.js), ctSignalID)
	if len(events) != 2 {
		t.Fatalf("got %d event messages, want 2 (repeats published)", len(events))
	}
	if !bytes.Equal(events[0].Data, events[1].Data) {
		t.Error("repeated poll published different data")
	}
	if n := ctEventCount(ctBatches(t, events)); n != 4 {
		t.Errorf("published %d events, want 4", n)
	}
}

func TestCollectNoSinkNoFetch(t *testing.T) {
	ctl := maxtimetest.New(t)
	ctl.Add(ctGoodEvents()...)
	col := ctNewCollector(t, clocktest.NewFake())
	got, err := ctCollect(t, col, ctAssignment(t, ctl, ctSignalID, nil))
	if !errors.Is(err, poller.ErrNoSink) {
		t.Fatalf("Collect err = %v, want poller.ErrNoSink", err)
	}
	if got != nil {
		t.Errorf("mark = %v, want nil", got)
	}
	if n := len(ctl.Requests()); n != 0 {
		t.Errorf("controller got %d requests, want 0", n)
	}
}

func TestUseSinkBadSinkErrors(t *testing.T) {
	emptyConn, err := structpb.NewStruct(map[string]any{})
	if err != nil {
		t.Fatalf("structpb.NewStruct: %v", err)
	}
	cases := map[string]*methodv1.Sink{
		"nil sink":       nil,
		"no destination": {},
		"nil connection": {Destination: &methodv1.Sink_Jetstream{Jetstream: &methodv1.JetStreamSink{}}},
		"no urls key":    {Destination: &methodv1.Sink_Jetstream{Jetstream: &methodv1.JetStreamSink{Connection: emptyConn}}},
		"empty urls":     ctSink(t),
	}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			col := ctNewCollector(t, clocktest.NewFake())
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := col.UseSink(ctx, s); !errors.Is(err, bus.ErrBadSink) {
				t.Errorf("UseSink err = %v, want bus.ErrBadSink", err)
			}
		})
	}
}

func TestUseSinkBadClearsSink(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := env.col.UseSink(ctx, nil); !errors.Is(err, bus.ErrBadSink) {
		t.Fatalf("UseSink(nil) err = %v, want bus.ErrBadSink", err)
	}
	got, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, ctSignalID, nil))
	if !errors.Is(err, poller.ErrNoSink) {
		t.Fatalf("Collect err = %v, want poller.ErrNoSink", err)
	}
	if got != nil {
		t.Errorf("mark = %v, want nil", got)
	}
	if n := len(env.ctl.Requests()); n != 0 {
		t.Errorf("controller got %d requests, want 0", n)
	}
	if msgs := ctMsgs(t, env.js); len(msgs) != 0 {
		t.Errorf("published %d messages, want 0", len(msgs))
	}
}

func TestUseSinkUnreachableNoError(t *testing.T) {
	srv := bustest.Start(t)
	url := srv.URL()
	srv.Stop()
	ctl := maxtimetest.New(t)
	ctl.Add(ctGoodEvents()...)
	col := ctNewCollector(t, clocktest.NewFake())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := col.UseSink(ctx, ctSink(t, url)); err != nil {
		t.Fatalf("UseSink to unreachable server: %v, want nil", err)
	}
	cctx, ccancel := context.WithTimeout(context.Background(), time.Second)
	defer ccancel()
	got, err := col.Collect(cctx, ctAssignment(t, ctl, ctSignalID, nil))
	if err == nil {
		t.Fatal("Collect with unreachable server: want error, got nil")
	}
	if errors.Is(err, poller.ErrNoSink) {
		t.Errorf("Collect err = %v, want a publish error, not poller.ErrNoSink", err)
	}
	if got != nil {
		t.Errorf("mark = %v, want nil", got)
	}
}

func TestUseSinkSameURLsKeeps(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := env.col.UseSink(ctx, ctSink(t, env.srv.URL())); err != nil {
		t.Fatalf("second UseSink: %v", err)
	}
	if _, err := ctCollect(t, env.col, ctAssignment(t, env.ctl, ctSignalID, nil)); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	events, _ := ctSplit(t, ctMsgs(t, env.js), ctSignalID)
	if len(events) != 1 {
		t.Errorf("got %d event messages, want 1", len(events))
	}
}

func TestUseSinkNewURLsReplace(t *testing.T) {
	env := ctSetup(t)
	env.ctl.Add(ctGoodEvents()...)
	a := ctAssignment(t, env.ctl, ctSignalID, nil)
	if _, err := ctCollect(t, env.col, a); err != nil {
		t.Fatalf("Collect on first sink: %v", err)
	}

	other := bustest.Start(t)
	otherJS := ctConnectJS(t, other.URL())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := env.col.UseSink(ctx, ctSink(t, other.URL())); err != nil {
		t.Fatalf("UseSink to second server: %v", err)
	}
	if _, err := ctCollect(t, env.col, a); err != nil {
		t.Fatalf("Collect on second sink: %v", err)
	}

	if n := len(ctMsgs(t, env.js)); n != 1 {
		t.Errorf("first server has %d messages, want 1", n)
	}
	if n := len(ctMsgs(t, otherJS)); n != 1 {
		t.Errorf("second server has %d messages, want 1", n)
	}
}

func TestCollectorNilClockWorks(t *testing.T) {
	srv := bustest.Start(t)
	js := ctConnectJS(t, srv.URL())
	ctl := maxtimetest.New(t)
	ctl.Add(ctGoodEvents()...)
	col := ctPublisher(nil)
	t.Cleanup(func() {
		if err := col.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := col.UseSink(ctx, ctSink(t, srv.URL())); err != nil {
		t.Fatalf("UseSink: %v", err)
	}
	got, err := ctCollect(t, col, ctAssignment(t, ctl, ctSignalID, nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if want := ctGoodMark(t); !proto.Equal(got, want) {
		t.Errorf("mark = %v, want %v", got, want)
	}
	if n := len(ctMsgs(t, js)); n != 1 {
		t.Errorf("published %d messages, want 1", n)
	}
}
