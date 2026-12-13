package e2e

// ASSUMPTIONS:
// - e2eTokens() maps token -> poller id; any key is a valid token for startPoller.
// - startPoller registers its own t.Cleanup that stops the poller, so the returned stop func is not called here.
// - bus.EventSubject(id) returns (string, error).
// - poller.NewPublisher returns one value whose Close() returns error.
// - CompactEvent.GetSequence() returns an integer type convertible to uint64.
// - Checkpoints().Failures(id string) []signals.Failure (internal/core/signals/pollstate.go).
// - Signal.Metadata is a map[string]any already populated by pollableSignal.
// - js.Stream / Info / GetMsg are the nats.go jetstream APIs. The core ensures stream.DefaultName in Serve,
//   which runs after startCore returns, so a missing stream means "not yet".

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus/bustest"
	openphasev1 "github.com/OpenPhase-Labs-Org/tsigma-sdk/gen/openphase/v1"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/poller"
	coreapp "github.com/OpenPhase-Labs-Org/tsigma/internal/core/app"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/stream"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/maxtime"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/maxtime/maxtimetest"
)

// mtFirstEvents are past America/New_York local stamps, IDs 1..3.
var mtFirstEvents = []maxtimetest.Event{
	{ID: 1, Stamp: "12-06-2026 10:00:01.0", Code: 1, Param: 2},
	{ID: 2, Stamp: "12-06-2026 10:00:02.0", Code: 82, Param: 5},
	{ID: 3, Stamp: "12-06-2026 10:00:03.0", Code: 8, Param: 2},
}

// mtLaterEvents follow mtFirstEvents in time and ID.
var mtLaterEvents = []maxtimetest.Event{
	{ID: 4, Stamp: "12-06-2026 10:00:04.0", Code: 9, Param: 2},
	{ID: 5, Stamp: "12-06-2026 10:00:05.0", Code: 10, Param: 2},
}

type mtRig struct {
	core *coreHandle
	ctrl *maxtimetest.Controller
	id   string
}

// mtStart runs a core (with natsURL when non-empty), one poller with a real
// MaxTime collector, and one maxtimetest controller holding events.
func mtStart(t *testing.T, natsURL, id string, events []maxtimetest.Event) mtRig {
	t.Helper()
	ctrl := maxtimetest.New(t)
	ctrl.Add(events...)

	tokens := e2eTokens()
	var opts []func(*coreapp.Config)
	if natsURL != "" {
		opts = append(opts, func(c *coreapp.Config) { c.NATSURL = natsURL })
	}
	core := startCore(t, tokens, opts...)

	sig := pollableSignal(id)
	sig.IPAddress = netip.MustParseAddr("127.0.0.1")
	sig.Metadata["collection"] = map[string]any{
		"method":                signals.MethodHTTPPull,
		"port":                  ctrl.Port(),
		"poll_interval_seconds": 1,
	}
	upsertSignal(t, core, sig)

	col := poller.NewPublisher(poller.PublisherOptions{Source: maxtime.Source{}, Provenance: maxtime.Provenance})
	t.Cleanup(func() {
		if err := col.Close(); err != nil {
			t.Errorf("collector Close: %v", err)
		}
	})

	token := ""
	for tok := range tokens {
		token = tok
		break
	}
	if token == "" {
		t.Fatal("e2eTokens returned no tokens")
	}
	startPoller(t, core.Addr, token, col)

	return mtRig{core: core, ctrl: ctrl, id: id}
}

func mtConnectJS(t *testing.T, url string) jetstream.JetStream {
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
	return js
}

// mtSequences returns the distinct event sequences published on cel.<id>.
// The last event is re-served on every poll (since overlap), so a raw count
// grows; distinct sequences do not.
func mtSequences(t *testing.T, js jetstream.JetStream, id string) map[uint64]bool {
	t.Helper()
	subj, err := bus.EventSubject(id)
	if err != nil {
		t.Fatalf("bus.EventSubject(%q): %v", id, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, stream.DefaultName)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		// The core ensures the stream in Serve, after startCore returns: not yet.
		return map[uint64]bool{}
	}
	if err != nil {
		t.Fatalf("js.Stream(%q): %v", stream.DefaultName, err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatalf("stream Info: %v", err)
	}
	seqs := map[uint64]bool{}
	for n := uint64(1); n <= info.State.Msgs; n++ {
		msg, err := s.GetMsg(ctx, n)
		if err != nil {
			t.Fatalf("GetMsg(%d): %v", n, err)
		}
		if msg.Subject != subj {
			continue
		}
		var batch openphasev1.CompactEventBatch
		if err := proto.Unmarshal(msg.Data, &batch); err != nil {
			t.Fatalf("unmarshal CompactEventBatch (seq %d): %v", n, err)
		}
		for _, ev := range batch.GetEvents() {
			seqs[uint64(ev.GetSequence())] = true
		}
	}
	return seqs
}

func mtWantSeqs(t *testing.T, got map[uint64]bool, n int) {
	t.Helper()
	if len(got) != n {
		t.Fatalf("distinct sequences = %d (%v), want %d", len(got), got, n)
	}
	for i := 1; i <= n; i++ {
		if !got[uint64(i)] {
			t.Fatalf("sequence %d missing from %v", i, got)
		}
	}
}

// mtFailureCount calls core.App.Store().Checkpoints().Failures(id) and returns
// the length of its slice or map result.
func mtFailureCount(t *testing.T, core *coreHandle, id string) int {
	t.Helper()
	return len(core.App.Store().Checkpoints().Failures(id))
}

func mtNewYork(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	return loc
}

func TestMaxTimeE2EPublishesEvents(t *testing.T) {
	srv := bustest.Start(t)
	t.Cleanup(srv.Stop)
	rig := mtStart(t, srv.URL(), "mt-e2e-pub", mtFirstEvents)
	js := mtConnectJS(t, srv.URL())

	n := len(mtFirstEvents)
	waitFor(t, "all events on cel subject", func() bool {
		return len(mtSequences(t, js, rig.id)) >= n
	})
	mtWantSeqs(t, mtSequences(t, js, rig.id), n)

	mark := waitForStoredMark(t, rig.core, rig.id)
	if mark.LastEventTimestamp == nil {
		t.Fatal("stored mark has no LastEventTimestamp")
	}
	want := time.Date(2026, 12, 6, 10, 0, 3, 0, mtNewYork(t))
	if !mark.LastEventTimestamp.Equal(want) {
		t.Fatalf("mark time = %v, want %v", *mark.LastEventTimestamp, want)
	}
	if mark.LastEventSequence == nil {
		t.Fatal("stored mark has no LastEventSequence")
	}
	if *mark.LastEventSequence != 3 {
		t.Fatalf("mark sequence = %d, want 3", *mark.LastEventSequence)
	}
}

func TestMaxTimeE2ENoNATSNoPublish(t *testing.T) {
	rig := mtStart(t, "", "mt-e2e-nonats", mtFirstEvents)

	waitFor(t, "poll failure recorded", func() bool {
		return mtFailureCount(t, rig.core, rig.id) > 0
	})
	if reqs := rig.ctrl.Requests(); len(reqs) != 0 {
		t.Fatalf("controller saw %d requests without a sink, want 0", len(reqs))
	}
}

func TestMaxTimeE2ESecondPollSince(t *testing.T) {
	srv := bustest.Start(t)
	t.Cleanup(srv.Stop)
	rig := mtStart(t, srv.URL(), "mt-e2e-since", mtFirstEvents)
	js := mtConnectJS(t, srv.URL())

	first := len(mtFirstEvents)
	waitFor(t, "first poll events", func() bool {
		return len(mtSequences(t, js, rig.id)) >= first
	})

	rig.ctrl.Add(mtLaterEvents...)
	total := first + len(mtLaterEvents)
	waitFor(t, "second poll events", func() bool {
		return len(mtSequences(t, js, rig.id)) >= total
	})
	mtWantSeqs(t, mtSequences(t, js, rig.id), total)

	reqs := rig.ctrl.Requests()
	if len(reqs) < 2 {
		t.Fatalf("controller saw %d requests, want at least 2", len(reqs))
	}
	if reqs[0].Path != maxtimetest.FullLogPath {
		t.Fatalf("first request path = %q, want %q", reqs[0].Path, maxtimetest.FullLogPath)
	}
	if got := reqs[0].Query.Get("since"); got != "" {
		t.Fatalf("first request since = %q, want empty (full log)", got)
	}
	sawSince := false
	for _, r := range reqs[1:] {
		if r.Query.Get("since") != "" {
			sawSince = true
			break
		}
	}
	if !sawSince {
		t.Fatal("no request after the first carried since")
	}
}
