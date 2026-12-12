package coord

// ASSUMPTIONS:
// - harness_test.go gains a `sink *methodv1.Sink` field on harnessConfig, passed to Options.Sink
//   in newHarness (pre-authorized edit in this phase).
// - newHarness with only the tokens map binds both pollers to a usable type, so streamOpen
//   succeeds for "tok-1" and "tok-2" without further options.
// - The server builds every FullAssignment from its own clone of Options.Sink, taken in NewServer.

import (
	"testing"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// withSink configures the sink the server sends in every FullAssignment.
func withSink(s *methodv1.Sink) harnessOption {
	return func(c *harnessConfig) { c.sink = s }
}

// sinkTokens is the two-poller token map used by the sink tests.
func sinkTokens() map[string]string {
	return map[string]string{"tok-1": "p1", "tok-2": "p2"}
}

// newJetStreamSinkForTest builds a JetStream sink whose connection holds urls = [url].
func newJetStreamSinkForTest(t *testing.T, url string) *methodv1.Sink {
	t.Helper()
	st, err := structpb.NewStruct(map[string]any{"urls": []any{url}})
	if err != nil {
		t.Fatalf("structpb.NewStruct: %v", err)
	}
	return &methodv1.Sink{
		Destination: &methodv1.Sink_Jetstream{
			Jetstream: &methodv1.JetStreamSink{Connection: st},
		},
	}
}

func TestSinkAbsentWhenUnset(t *testing.T) {
	h := newHarness(t, sinkTokens())
	_, fa := streamOpen(t, h, "tok-1")
	if fa == nil {
		t.Fatal("streamOpen returned a nil FullAssignment")
	}
	if got := fa.GetSink(); got != nil {
		t.Fatalf("FullAssignment sink = %v, want nil when no sink is configured", got)
	}
}

func TestSinkSentEqualToConfig(t *testing.T) {
	want := newJetStreamSinkForTest(t, "nats://127.0.0.1:4222")
	h := newHarness(t, sinkTokens(), withSink(proto.Clone(want).(*methodv1.Sink)))
	_, fa := streamOpen(t, h, "tok-1")
	if fa == nil {
		t.Fatal("streamOpen returned a nil FullAssignment")
	}
	got := fa.GetSink()
	if got == nil {
		t.Fatal("FullAssignment sink is nil, want the configured sink")
	}
	if !proto.Equal(got, want) {
		t.Fatalf("FullAssignment sink = %v, want %v", got, want)
	}
	urls := got.GetJetstream().GetConnection().GetFields()["urls"].GetListValue().GetValues()
	if len(urls) != 1 || urls[0].GetStringValue() != "nats://127.0.0.1:4222" {
		t.Fatalf("sink urls = %v, want [nats://127.0.0.1:4222]", urls)
	}
}

func TestSinkSentToEachPoller(t *testing.T) {
	want := newJetStreamSinkForTest(t, "nats://127.0.0.1:4222")
	h := newHarness(t, sinkTokens(), withSink(proto.Clone(want).(*methodv1.Sink)))
	h.AddSignal(t, "sig-1")
	h.AddSignal(t, "sig-2")

	for _, tok := range []string{"tok-1", "tok-2"} {
		_, fa := streamOpen(t, h, tok)
		if fa == nil {
			t.Fatalf("%s: streamOpen returned a nil FullAssignment", tok)
		}
		got := fa.GetSink()
		if got == nil {
			t.Fatalf("%s: FullAssignment sink is nil, want the configured sink", tok)
		}
		if !proto.Equal(got, want) {
			t.Fatalf("%s: FullAssignment sink = %v, want %v", tok, got, want)
		}
	}
}

func TestSinkCopiedAtNewServer(t *testing.T) {
	orig := newJetStreamSinkForTest(t, "nats://127.0.0.1:4222")
	want := proto.Clone(orig).(*methodv1.Sink)
	h := newHarness(t, sinkTokens(), withSink(orig))

	// Mutate the caller's sink after NewServer has run inside newHarness.
	orig.GetJetstream().GetConnection().Fields["urls"] = structpb.NewStringValue("x")

	_, fa := streamOpen(t, h, "tok-1")
	if fa == nil {
		t.Fatal("streamOpen returned a nil FullAssignment")
	}
	got := fa.GetSink()
	if got == nil {
		t.Fatal("FullAssignment sink is nil, want the configured sink")
	}
	if !proto.Equal(got, want) {
		t.Fatalf("FullAssignment sink = %v, want the sink as configured %v", got, want)
	}
}
