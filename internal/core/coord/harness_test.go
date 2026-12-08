package coord

// ASSUMPTIONS:
// - Shared fixtures for the coord package tests (D1 writes it, D2 reuses it).
// - coord.NewServer(Options{Signals, Engine, Marks, Identities, Clock, TickInterval}) *Server;
//   *Server implements coordv1.CoordinationServiceServer.
// - (*Server).Start(ctx) runs until ctx ends; its return value (if any) is not inspected, so it is
//   launched in its own goroutine.
// - coord.NewTokenIdentities(map[string]string /* token -> poller id */) Identities.
// - coord.EngineOwners{Engine: e} implements marks.Owners; coord.StoreSignals{Store: s} implements
//   marks.Signals (both from adapters.go).
// - *clocktest.Fake satisfies clock.Clock.
// - signals.NewStore(StoreOptions{Clock, DefaultPollInterval, DefaultTimezone, SubscriberBuffer,
//   Checkpoints}); signals.NewCheckpointStore(WithPutError(err)).
// - assign.NewPools(Options{Clock}); Pools.Assignment(pollerID) and Pools.Unassigned() are safe to
//   read while the Server runs (Pools has an internal mutex).
// - marks.NewPolicy(Options{Clock, Checkpoints, Owners, Signals}).
// - The collection method is written as the literal "http_pull" (signals.MethodHTTPPull) so the
//   metadata map holds a plain JSON string.
// - The Server applies Store changes asynchronously, so AddSignal waits until the Engine knows the
//   signal before returning.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/test/bufconn"

	coordv1 "github.com/OpenPhase-Labs-Org/tsigma/gen/tsigma/coord/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock/clocktest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/assign"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/marks"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

const (
	harnessBufSize             = 1 << 20
	harnessMethod              = "http_pull"
	harnessSignalIP            = "192.0.2.10"
	harnessDefaultPollInterval = 300 * time.Second
	harnessDefaultTimezone     = "America/New_York"
	harnessWait                = 5 * time.Second
)

type harnessConfig struct {
	putErr      error
	pollerTypes map[string]string
	sink        *coordv1.Sink
}

type harnessOption func(*harnessConfig)

// harness is a running coordination Server served over bufconn, with the
// collaborators it was built from exposed for assertions.
type harness struct {
	Clock  *clocktest.Fake
	Store  *signals.Store
	Engine *assign.Pools
	Marks  *marks.Policy
	Server *Server
	Client coordv1.CoordinationServiceClient

	pollerIDs []string
}

func newHarness(t *testing.T, tokens map[string]string, opts ...harnessOption) *harness {
	t.Helper()

	var cfg harnessConfig
	for _, opt := range opts {
		opt(&cfg)
	}

	var cpOpts []signals.CheckpointOption
	if cfg.putErr != nil {
		cpOpts = append(cpOpts, signals.WithPutError(cfg.putErr))
	}
	checkpoints := signals.NewCheckpointStore(cpOpts...)

	clk := clocktest.NewFake()
	store := signals.NewStore(signals.StoreOptions{
		Clock:               clk,
		DefaultPollInterval: harnessDefaultPollInterval,
		DefaultTimezone:     harnessDefaultTimezone,
		SubscriberBuffer:    256,
		Checkpoints:         checkpoints,
	})
	engine := assign.NewPools(assign.Options{Clock: clk})
	policy := marks.NewPolicy(marks.Options{
		Clock:       clk,
		Checkpoints: checkpoints,
		Owners:      EngineOwners{Engine: engine},
		Signals:     StoreSignals{Store: store},
	})
	pollerTypes := cfg.pollerTypes
	if pollerTypes == nil {
		pollerTypes = make(map[string]string, len(tokens))
		for _, id := range tokens {
			pollerTypes[id] = signals.ControllerTypeMaxTime
		}
	}
	srv := NewServer(Options{
		Signals:     store,
		Engine:      engine,
		Marks:       policy,
		Identities:  NewTokenIdentities(tokens),
		PollerTypes: pollerTypes,
		Clock:       clk,
		Sink:        cfg.sink,
	})

	ctx, cancel := context.WithCancel(context.Background())
	go srv.Start(ctx)

	lis := bufconn.Listen(harnessBufSize)
	gs := grpc.NewServer()
	coordv1.RegisterCoordinationServiceServer(gs, srv)
	go func() {
		if err := gs.Serve(lis); err != nil {
			t.Errorf("Serve: %v", err)
		}
	}()

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		gs.Stop()
		cancel()
		if cerr := lis.Close(); cerr != nil {
			t.Errorf("close listener: %v", cerr)
		}
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close client conn: %v", err)
		}
		gs.Stop()
		cancel()
		if err := lis.Close(); err != nil {
			t.Errorf("close listener: %v", err)
		}
	})

	ids := make([]string, 0, len(tokens))
	for _, id := range tokens {
		ids = append(ids, id)
	}

	return &harness{
		Clock:     clk,
		Store:     store,
		Engine:    engine,
		Marks:     policy,
		Server:    srv,
		Client:    coordv1.NewCoordinationServiceClient(conn),
		pollerIDs: ids,
	}
}

// Connect opens a Connect stream carrying "authorization: Bearer <token>".
func (h *harness) Connect(t *testing.T, token string) coordv1.CoordinationService_ConnectClient {
	t.Helper()
	return h.ConnectWithMetadata(t, "authorization", "Bearer "+token)
}

// ConnectWithMetadata opens a Connect stream with exactly the given metadata
// key/value pairs (none at all when kv is empty).
func (h *harness) ConnectWithMetadata(t *testing.T, kv ...string) coordv1.CoordinationService_ConnectClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if len(kv) > 0 {
		ctx = metadata.AppendToOutgoingContext(ctx, kv...)
	}
	stream, err := h.Client.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return stream
}

// AddSignal upserts a pollable http_pull signal with a minimal collection block.
func (h *harness) AddSignal(t *testing.T, id string) {
	t.Helper()
	h.AddSignalWithCollection(t, id, map[string]any{"method": harnessMethod})
}

// AddSignalWithCollection upserts a pollable maxtime signal with the given
// collection block and waits until the Server has fed it to the Engine.
func (h *harness) AddSignalWithCollection(t *testing.T, id string, collection map[string]any) {
	t.Helper()
	h.AddTypedSignal(t, id, signals.ControllerTypeMaxTime, collection)
}

// AddTypedSignal upserts a pollable signal of controller type typeID with the
// given collection block and waits until the Server has fed it to the Engine.
func (h *harness) AddTypedSignal(t *testing.T, id, typeID string, collection map[string]any) {
	t.Helper()
	sig := signals.Signal{
		SignalID:         id,
		PrimaryStreet:    "Peachtree St",
		ControllerTypeID: typeID,
		Enabled:          true,
		IPAddress:        netip.MustParseAddr(harnessSignalIP),
		Metadata:         map[string]any{"collection": collection},
	}
	if err := h.Store.Upsert(sig); err != nil {
		t.Fatalf("Upsert(%q): %v", id, err)
	}
	h.waitEngineKnows(t, id)
}

func (h *harness) waitEngineKnows(t *testing.T, id string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("engine to learn of signal %q", id), func() bool { return h.engineKnows(id) })
}

// waitFor polls cond until it holds, failing the test after harnessWait.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(harnessWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func (h *harness) engineKnows(id string) bool {
	if slices.Contains(h.Engine.Unassigned(), id) {
		return true
	}
	for _, p := range h.pollerIDs {
		if slices.Contains(h.Engine.Assignment(p), id) {
			return true
		}
	}
	return false
}

// helloRequest builds a Hello carrying any held marks.
func helloRequest(held ...*coordv1.MarkReport) *coordv1.ConnectRequest {
	return &coordv1.ConnectRequest{Payload: &coordv1.ConnectRequest_Hello{Hello: &coordv1.Hello{HeldMarks: held}}}
}

// markReportRequest builds a MarkReport for signalID, with mark if one is given.
func markReportRequest(signalID string, mark ...*coordv1.HighWaterMark) *coordv1.ConnectRequest {
	r := &coordv1.MarkReport{SignalId: signalID, Method: harnessMethod}
	if len(mark) > 0 {
		r.Mark = mark[0]
	}
	return &coordv1.ConnectRequest{Payload: &coordv1.ConnectRequest_MarkReport{MarkReport: r}}
}

// sendRequest sends req; io.EOF is tolerated because the server may already
// have closed the stream (the status then arrives on Recv).
func sendRequest(t *testing.T, stream coordv1.CoordinationService_ConnectClient, req *coordv1.ConnectRequest) {
	t.Helper()
	if err := stream.Send(req); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("Send: %v", err)
	}
}

// recvWithin receives one message, failing the test if none arrives in time.
func recvWithin(t *testing.T, stream coordv1.CoordinationService_ConnectClient) (*coordv1.ConnectResponse, error) {
	t.Helper()
	type result struct {
		resp *coordv1.ConnectResponse
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := stream.Recv()
		ch <- result{resp: resp, err: err}
	}()
	select {
	case r := <-ch:
		return r.resp, r.err
	case <-time.After(harnessWait):
		t.Fatalf("no message or status within %v", harnessWait)
		return nil, nil
	}
}

// recvFullAssignment receives one message and requires it to be a FullAssignment.
func recvFullAssignment(t *testing.T, stream coordv1.CoordinationService_ConnectClient) *coordv1.FullAssignment {
	t.Helper()
	resp, err := recvWithin(t, stream)
	if err != nil {
		t.Fatalf("Recv: %v", err)
	}
	fa := resp.GetFullAssignment()
	if fa == nil {
		t.Fatalf("first response is not a FullAssignment: %v", resp)
	}
	return fa
}

// helloAndAssignment sends Hello and returns the FullAssignment that follows.
func helloAndAssignment(t *testing.T, stream coordv1.CoordinationService_ConnectClient) *coordv1.FullAssignment {
	t.Helper()
	sendRequest(t, stream, helloRequest())
	return recvFullAssignment(t, stream)
}

func controllersByID(fa *coordv1.FullAssignment) map[string]*coordv1.ControllerAssignment {
	out := make(map[string]*coordv1.ControllerAssignment, len(fa.GetControllers()))
	for _, c := range fa.GetControllers() {
		out[c.GetSignalId()] = c
	}
	return out
}

func controllerIDs(fa *coordv1.FullAssignment) []string {
	ids := make([]string, 0, len(fa.GetControllers()))
	for _, c := range fa.GetControllers() {
		ids = append(ids, c.GetSignalId())
	}
	slices.Sort(ids)
	return ids
}

// withPollerTypes makes newHarness pass exactly types (poller id ->
// controller type id) as Options.PollerTypes, so a poller id left out of it
// is untyped.
func withPollerTypes(types map[string]string) harnessOption {
	return func(c *harnessConfig) {
		c.pollerTypes = types
	}
}
