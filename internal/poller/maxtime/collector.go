package maxtime

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	coordv1 "github.com/OpenPhase-Labs-Org/tsigma/gen/tsigma/coord/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/bus"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/client"
)

// ErrNoSink reports a Collect while the collector has no usable sink.
var ErrNoSink = errors.New("maxtime: no sink")

// ErrBadSink reports a sink that is nil, names no JetStream destination,
// or carries no urls. It is bus.ErrBadSink.
var ErrBadSink = bus.ErrBadSink

// provenance is the header provenance set on every published message.
var provenance = bus.Provenance{Method: bus.MethodHTTPPull, Decoder: "maxtime"}

// headerRoom is the part of the NATS max payload kept free for headers.
const headerRoom = 4096

// fallbackMaxPayload is the NATS server default max payload, used as the
// batch limit while the connection has not yet learned the server's own.
const fallbackMaxPayload = 1 << 20

var (
	_ client.Collector = (*Collector)(nil)
	_ client.SinkUser  = (*Collector)(nil)
)

// CollectorOptions configures a Collector. A nil Clock means clock.Real().
type CollectorOptions struct {
	Fetcher Fetcher
	Clock   clock.Clock
}

// Collector polls MaxTime controllers, decodes their logs and publishes
// the events to the JetStream sink the core names.
type Collector struct {
	fetcher Fetcher
	clock   clock.Clock

	mu   sync.Mutex
	urls string
	nc   *nats.Conn
	js   jetstream.JetStream
}

// NewCollector returns a Collector with no sink; UseSink gives it one.
func NewCollector(opts CollectorOptions) *Collector {
	clk := opts.Clock
	if clk == nil {
		clk = clock.Real()
	}
	return &Collector{fetcher: opts.Fetcher, clock: clk}
}

// UseSink connects to the NATS URLs the sink names. The same URLs keep
// the current connection; different URLs replace it and close the old
// one. A bad sink clears the current sink and returns ErrBadSink. An
// unreachable server is not an error: the connection keeps retrying.
func (c *Collector) UseSink(_ context.Context, s *coordv1.Sink) error {
	urls, err := bus.SinkURLs(s)
	if err != nil {
		c.setConn("", nil, nil)
		return err
	}
	c.mu.Lock()
	same := c.nc != nil && c.urls == urls
	c.mu.Unlock()
	if same {
		return nil
	}
	nc, err := nats.Connect(urls, nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1))
	if err != nil {
		c.setConn("", nil, nil)
		return fmt.Errorf("maxtime: connect sink: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		c.setConn("", nil, nil)
		return fmt.Errorf("maxtime: jetstream: %w", err)
	}
	c.setConn(urls, nc, js)
	return nil
}

// setConn installs a connection, closing the one it replaces.
func (c *Collector) setConn(urls string, nc *nats.Conn, js jetstream.JetStream) {
	c.mu.Lock()
	old := c.nc
	c.urls, c.nc, c.js = urls, nc, js
	c.mu.Unlock()
	if old != nil && old != nc {
		old.Close()
	}
}

// Close closes the NATS connection, if any.
func (c *Collector) Close() error {
	c.setConn("", nil, nil)
	return nil
}

// Collect fetches assignment a's event log, decodes it and publishes it.
// It returns the mark only after every publish is acked; with no events
// it returns the incoming mark unchanged.
func (c *Collector) Collect(ctx context.Context, a *coordv1.ControllerAssignment) (*coordv1.HighWaterMark, error) {
	c.mu.Lock()
	nc, js := c.nc, c.js
	c.mu.Unlock()
	if js == nil {
		return nil, ErrNoSink
	}
	signalID := a.GetSignalId()
	evSubj, err := bus.EventSubject(signalID)
	if err != nil {
		return nil, fmt.Errorf("maxtime: %w", err)
	}
	failSubj, err := bus.FailSubject(signalID)
	if err != nil {
		return nil, fmt.Errorf("maxtime: %w", err)
	}

	format, loc, err := logFormat(a)
	if err != nil {
		return nil, err
	}
	now := c.clock.Now()
	body, err := c.fetcher.Fetch(ctx, a, now)
	if err != nil {
		return nil, err
	}
	events, failures, err := Decode(body, format, loc, now)
	if err != nil {
		if perr := bus.Publish(ctx, js, provenance, failSubj, body, err.Error()); perr != nil {
			return nil, errors.Join(err, perr)
		}
		return nil, err
	}
	for _, f := range failures {
		if err := bus.Publish(ctx, js, provenance, failSubj, []byte(f.Raw), f.Reason); err != nil {
			return nil, err
		}
	}
	if len(events) == 0 {
		return a.GetHighWaterMark(), nil
	}

	limit := int(nc.MaxPayload())
	if limit <= 0 {
		limit = fallbackMaxPayload
	}
	batches, err := bus.Build(signalID, events, limit-headerRoom)
	if err != nil {
		return nil, fmt.Errorf("maxtime: build batches: %w", err)
	}
	for _, b := range batches {
		data, err := proto.Marshal(b)
		if err != nil {
			return nil, fmt.Errorf("maxtime: marshal batch: %w", err)
		}
		if err := bus.Publish(ctx, js, provenance, evSubj, data, ""); err != nil {
			return nil, err
		}
	}
	return markOf(events), nil
}

// markOf returns the mark covering events: the latest event time (UTC)
// and the highest event ID.
func markOf(events []Event) *coordv1.HighWaterMark {
	latest := events[0].Time
	seq := events[0].Sequence
	for _, e := range events[1:] {
		if e.Time.After(latest) {
			latest = e.Time
		}
		if e.Sequence > seq {
			seq = e.Sequence
		}
	}
	return &coordv1.HighWaterMark{
		LastEventTimestamp: timestamppb.New(latest.UTC()),
		LastEventSequence:  proto.Uint64(seq),
	}
}
