package stream_test

// ASSUMPTIONS:
// - (*app.App).Serve, after ctx is cancelled, returns an error that does not wrap stream.ErrEnsure (nil or otherwise).
// - Serve may or may not close lis on an early Ensure failure; the test closes it and tolerates net.ErrClosed.
// - An app.Config without Tokens and PollerMethods is valid for Serve.

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus/bustest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/app"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/stream"
)

const streamTestTimezone = "America/New_York"

// connectStreamJS connects to url and returns a JetStream context. The
// connection is closed when the test ends.
func connectStreamJS(t *testing.T, url string) (*nats.Conn, jetstream.JetStream) {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("nats.Connect(%q): %v", url, err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	return nc, js
}

// streamInfo fetches the current config of the named stream.
func streamInfo(t *testing.T, js jetstream.JetStream, name string) *jetstream.StreamInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, name)
	if err != nil {
		t.Fatalf("js.Stream(%q): %v", name, err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatalf("Info(%q): %v", name, err)
	}
	return info
}

// checkStreamSubjects asserts the stream carries exactly the bus wildcards.
func checkStreamSubjects(t *testing.T, got []string) {
	t.Helper()
	want := []string{bus.EventWildcard, bus.FailWildcard}
	if len(got) != len(want) {
		t.Fatalf("Subjects = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Subjects = %v, want %v", got, want)
		}
	}
}

// streamWaitForWithin polls cond every 10 ms until it holds or d elapses.
func streamWaitForWithin(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// listenStream opens a loopback listener and closes it when the test ends,
// tolerating a listener Serve has already closed.
func listenStream(t *testing.T) net.Listener {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	t.Cleanup(func() {
		if err := lis.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("lis.Close: %v", err)
		}
	})
	return lis
}

func TestStreamDefaultsValues(t *testing.T) {
	if stream.DefaultName != "TSIGMA_EVENTS" {
		t.Errorf("DefaultName = %q, want TSIGMA_EVENTS", stream.DefaultName)
	}
	if stream.DefaultReplicas != 1 {
		t.Errorf("DefaultReplicas = %d, want 1", stream.DefaultReplicas)
	}
	if stream.DefaultMaxAge != 24*time.Hour {
		t.Errorf("DefaultMaxAge = %v, want 24h", stream.DefaultMaxAge)
	}
}

func TestEnsureCreatesDefaults(t *testing.T) {
	srv := bustest.Start(t)
	_, js := connectStreamJS(t, srv.URL())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := stream.Ensure(ctx, js, stream.Config{}); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	info := streamInfo(t, js, stream.DefaultName)
	if info.Config.Name != stream.DefaultName {
		t.Errorf("Name = %q, want %q", info.Config.Name, stream.DefaultName)
	}
	checkStreamSubjects(t, info.Config.Subjects)
	if info.Config.Storage != jetstream.FileStorage {
		t.Errorf("Storage = %v, want FileStorage", info.Config.Storage)
	}
	if info.Config.Replicas != 1 {
		t.Errorf("Replicas = %d, want 1", info.Config.Replicas)
	}
	if info.Config.MaxAge != 24*time.Hour {
		t.Errorf("MaxAge = %v, want 24h", info.Config.MaxAge)
	}
}

func TestEnsureUsesGivenConfig(t *testing.T) {
	srv := bustest.Start(t)
	_, js := connectStreamJS(t, srv.URL())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cfg := stream.Config{Name: "TEST_EVENTS", Replicas: 1, MaxAge: 2 * time.Hour}
	if err := stream.Ensure(ctx, js, cfg); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	info := streamInfo(t, js, "TEST_EVENTS")
	if info.Config.Name != "TEST_EVENTS" {
		t.Errorf("Name = %q, want TEST_EVENTS", info.Config.Name)
	}
	checkStreamSubjects(t, info.Config.Subjects)
	if info.Config.Storage != jetstream.FileStorage {
		t.Errorf("Storage = %v, want FileStorage", info.Config.Storage)
	}
	if info.Config.Replicas != 1 {
		t.Errorf("Replicas = %d, want 1", info.Config.Replicas)
	}
	if info.Config.MaxAge != 2*time.Hour {
		t.Errorf("MaxAge = %v, want 2h", info.Config.MaxAge)
	}
}

func TestEnsurePartialDefaults(t *testing.T) {
	srv := bustest.Start(t)
	_, js := connectStreamJS(t, srv.URL())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := stream.Ensure(ctx, js, stream.Config{Name: "PARTIAL_EVENTS"}); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	info := streamInfo(t, js, "PARTIAL_EVENTS")
	if info.Config.Replicas != stream.DefaultReplicas {
		t.Errorf("Replicas = %d, want %d", info.Config.Replicas, stream.DefaultReplicas)
	}
	if info.Config.MaxAge != stream.DefaultMaxAge {
		t.Errorf("MaxAge = %v, want %v", info.Config.MaxAge, stream.DefaultMaxAge)
	}
}

func TestEnsureIdempotent(t *testing.T) {
	srv := bustest.Start(t)
	_, js := connectStreamJS(t, srv.URL())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := stream.Ensure(ctx, js, stream.Config{}); err != nil {
		t.Fatalf("first Ensure: %v", err)
	}
	if err := stream.Ensure(ctx, js, stream.Config{}); err != nil {
		t.Fatalf("second Ensure: %v", err)
	}

	lister := js.StreamNames(ctx)
	var names []string
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		t.Fatalf("StreamNames: %v", err)
	}
	if len(names) != 1 || names[0] != stream.DefaultName {
		t.Fatalf("streams = %v, want exactly [%s]", names, stream.DefaultName)
	}
}

func TestEnsureUpdatesMaxAge(t *testing.T) {
	srv := bustest.Start(t)
	_, js := connectStreamJS(t, srv.URL())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	existing := jetstream.StreamConfig{
		Name:     stream.DefaultName,
		Subjects: []string{bus.EventWildcard, bus.FailWildcard},
		Storage:  jetstream.FileStorage,
		Replicas: 1,
		MaxAge:   1 * time.Hour,
	}
	if _, err := js.CreateOrUpdateStream(ctx, existing); err != nil {
		t.Fatalf("create existing stream: %v", err)
	}

	if err := stream.Ensure(ctx, js, stream.Config{MaxAge: 3 * time.Hour}); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	info := streamInfo(t, js, stream.DefaultName)
	if info.Config.MaxAge != 3*time.Hour {
		t.Errorf("MaxAge = %v, want 3h", info.Config.MaxAge)
	}
	checkStreamSubjects(t, info.Config.Subjects)
}

func TestEnsureUnreachableErrors(t *testing.T) {
	srv := bustest.Start(t)
	_, js := connectStreamJS(t, srv.URL())
	srv.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := stream.Ensure(ctx, js, stream.Config{})
	if err == nil {
		t.Fatal("Ensure with NATS down: got nil error")
	}
	if !errors.Is(err, stream.ErrEnsure) {
		t.Fatalf("Ensure error = %v, want wrapping stream.ErrEnsure", err)
	}
}

func TestServeCreatesStream(t *testing.T) {
	srv := bustest.Start(t)
	_, js := connectStreamJS(t, srv.URL())
	lis := listenStream(t)

	a, err := app.New(app.Config{NATSURL: srv.URL(), DefaultTimezone: streamTestTimezone})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx, lis) }()

	streamWaitForWithin(t, "stream "+stream.DefaultName, 5*time.Second, func() bool {
		lookup, lcancel := context.WithTimeout(context.Background(), time.Second)
		defer lcancel()
		_, err := js.Stream(lookup, stream.DefaultName)
		return err == nil
	})

	cancel()
	select {
	case err := <-done:
		if errors.Is(err, stream.ErrEnsure) {
			t.Fatalf("Serve returned ErrEnsure after stream was created: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return within 10s of cancel")
	}
}

func TestServeNATSDownErrors(t *testing.T) {
	srv := bustest.Start(t)
	url := srv.URL()
	srv.Stop()
	lis := listenStream(t)

	a, err := app.New(app.Config{NATSURL: url, DefaultTimezone: streamTestTimezone})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx, lis) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve with NATS down: got nil error")
		}
		if !errors.Is(err, stream.ErrEnsure) {
			t.Fatalf("Serve error = %v, want wrapping stream.ErrEnsure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not fail within 10s with NATS down")
	}
}
