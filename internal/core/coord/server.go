// Package coord is the core side of the poller coordination stream
// (ADR-0009).
//
// Rules:
//   - a stream must carry "authorization: Bearer <token>" for a known
//     poller, else it ends with codes.Unauthenticated; the poller id comes
//     only from that token, never from a message field;
//   - a poller's method id comes only from Options.PollerMethods, never
//     from the poller; a poller with no method id ends with
//     codes.PermissionDenied and is assigned nothing;
//   - the first message on a stream must be Hello, else it ends with
//     codes.FailedPrecondition; a Hello whose method_id differs from the
//     poller's bound method id ends with codes.PermissionDenied and is
//     assigned nothing;
//   - each pollable signal is assigned within the pool of its effective
//     method id, and each poller connects into its own method id's pool, so
//     balancing and failover never cross method ids;
//   - after Hello the core sends one FullAssignment holding every signal
//     the Pools assign to that poller, with its collection config
//     (credentials included), poll interval, time zone and stored mark,
//     and the sink from Options.Sink where pollers publish events
//     (decision 13); the Server keeps its own copy of that sink;
//   - marks in Hello.held_marks are applied through the marks Policy before
//     the FullAssignment is built, so it carries them;
//   - later assignment changes reach each affected poller as an AssignmentChange
//     without a request;
//   - a MarkReport is applied through the marks Policy; an error comes back
//     as MarkRejected for that signal and the stream stays open; an accepted
//     one is recorded as a successful poll, silent when the mark did not
//     advance;
//   - a CollectFailure from the poller holding the signal is recorded as a
//     failed poll of kind poll, at the message's time or the clock's now;
//     from any other poller it comes back as MarkRejected and is not
//     recorded; a failing signal stays assigned;
//   - an unpollable signal is recorded as a failure of kind config when its
//     reason first appears or changes, not on every reconcile;
//   - when a stream ends the Pools are told the poller disconnected, so its
//     grace period starts;
//   - a newer stream for the same poller replaces the older one, which ends
//     with codes.Aborted; the older stream's end does not disconnect the
//     poller;
//   - credentials are sent only on the authenticated stream of the poller
//     that holds the signal, and are never logged (decision 9);
//   - Start keeps the Pools in step with the signal Store and ticks them on
//     the injected clock; the Server serializes the Pools calls that change
//     assignment, while ownership reads (EngineOwners) rely on the Pools'
//     own mutex.
package coord

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/assign"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/marks"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

// DefaultTickInterval is how often Start ticks the Pools so grace periods
// expire.
const DefaultTickInterval = time.Second

// authorizationKey is the metadata key carrying the poller's bearer token.
const authorizationKey = "authorization"

// bearerScheme is the authorization scheme, compared case-insensitively.
const bearerScheme = "bearer "

// ErrUnauthenticated is returned (as codes.Unauthenticated) for a stream
// without a valid poller token.
var ErrUnauthenticated = errors.New("coord: unauthenticated stream")

// ErrHelloRequired is returned (as codes.FailedPrecondition) when the first
// message on a stream is not Hello.
var ErrHelloRequired = errors.New("coord: first message must be Hello")

// ErrSuperseded is returned (as codes.Aborted) to a stream replaced by a
// newer stream for the same poller.
var ErrSuperseded = errors.New("coord: stream superseded by a newer connection")

// ErrNoMethod reports a poller instance id with no method id bound to it;
// such a stream ends with codes.PermissionDenied.
var ErrNoMethod = errors.New("coord: poller has no method id")

// ErrMethodMismatch reports a Hello whose method_id differs from the method
// id bound to the poller instance; such a stream ends with
// codes.PermissionDenied.
var ErrMethodMismatch = errors.New("coord: hello method id does not match the token")

// Options configures a Server.
type Options struct {
	// Signals is the signal store; required.
	Signals *signals.Store
	// Engine is the assignment Pools: it assigns signals to pollers within
	// per-method-id pools; required.
	Engine *assign.Pools
	// Marks is the high-water mark policy; required.
	Marks *marks.Policy
	// Identities resolves stream tokens to poller ids; required.
	Identities Identities
	// PollerMethods maps a poller instance id to its method id. An instance
	// id missing from it, or mapped to "", is refused at Connect.
	PollerMethods map[string]string
	// Clock is the time source for the tick loop; nil means clock.Real().
	Clock clock.Clock
	// TickInterval is how often the Pools are ticked; zero or negative
	// means DefaultTickInterval.
	TickInterval time.Duration
	// Sink names where pollers publish events; it is sent in every
	// FullAssignment. NewServer keeps its own copy. nil means pollers get
	// no sink.
	Sink *methodv1.Sink
}

// Server serves MethodService.
type Server struct {
	methodv1.UnimplementedMethodServiceServer

	store         *signals.Store
	marks         *marks.Policy
	identities    Identities
	pollerMethods map[string]string
	clock         clock.Clock
	tick          time.Duration
	// sink is the server's own copy of Options.Sink; it is never mutated,
	// so every session may send it.
	sink *methodv1.Sink

	// mu serializes Pools calls so each call's Deltas and the assignment
	// read after it describe one consistent state.
	mu     sync.Mutex
	engine *assign.Pools
	known  map[string]knownSignal // pollable signal id -> what was fed to the Pools
	// unpollable maps an unpollable signal id to the reason last recorded
	// for it, so a config failure is recorded only when the reason changes.
	unpollable map[string]signals.Reason
	// sessions maps poller id to its live stream.
	sessions map[string]*session
}

// NewServer returns a Server configured by opts, with a nil Clock replaced
// by clock.Real() and a non-positive TickInterval by DefaultTickInterval.
func NewServer(opts Options) *Server {
	if opts.Clock == nil {
		opts.Clock = clock.Real()
	}
	if opts.TickInterval <= 0 {
		opts.TickInterval = DefaultTickInterval
	}
	var sink *methodv1.Sink
	if opts.Sink != nil {
		sink = proto.Clone(opts.Sink).(*methodv1.Sink)
	}
	return &Server{
		store:         opts.Signals,
		marks:         opts.Marks,
		identities:    opts.Identities,
		pollerMethods: copyPollerMethods(opts.PollerMethods),
		clock:         opts.Clock,
		tick:          opts.TickInterval,
		sink:          sink,
		engine:        opts.Engine,
		known:         map[string]knownSignal{},
		unpollable:    map[string]signals.Reason{},
		sessions:      map[string]*session{},
	}
}

// Start loads the pollable signals into the Pools, follows Store changes
// and ticks the Pools every TickInterval on the injected clock, until ctx
// ends.
func (s *Server) Start(ctx context.Context) {
	sub := s.store.Subscribe()
	defer func() { sub.Close() }()
	s.reconcile(nil)

	timer := s.clock.NewTimer(s.tick)
	defer func() { timer.Stop() }()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C():
			s.mu.Lock()
			s.push(s.engine.Tick(), "")
			s.mu.Unlock()
			timer = s.clock.NewTimer(s.tick)
		case ev, ok := <-sub.Events():
			if !ok {
				return
			}
			updated := map[string]bool{}
			markUpdated(ev, updated)
			drainEvents(sub, updated)
			if sub.Overflowed() {
				// Events were dropped: resubscribe and treat every known
				// signal as possibly updated.
				sub.Close()
				sub = s.store.Subscribe()
				s.mu.Lock()
				for id := range s.known {
					updated[id] = true
				}
				s.mu.Unlock()
			}
			s.reconcile(updated)
		}
	}
}

// drainEvents takes every event already queued on sub without blocking, so
// a burst of changes costs one reconcile.
func drainEvents(sub *signals.Subscription, updated map[string]bool) {
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				return
			}
			markUpdated(ev, updated)
		default:
			return
		}
	}
}

// markUpdated records ev's signal in updated when ev reports an update; it
// is the one place that decides what a Store event means to reconcile.
func markUpdated(ev signals.ChangeEvent, updated map[string]bool) {
	if ev.Kind == signals.ChangeUpdated {
		updated[ev.SignalID] = true
	}
}

// knownSignal is what reconcile last fed the Pools for one pollable signal.
type knownSignal struct {
	interval time.Duration
	methodID string
}

// reconcile brings the Pools in line with the Store's pollable signals, each
// in the pool of its effective method id. A signal in updated, or whose poll
// interval or method id changed, is reported to the Pools as updated.
func (s *Server) reconcile(updated map[string]bool) {
	pollable, unpollable := s.store.ListPollable()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordUnpollable(unpollable)
	seen := make(map[string]bool, len(pollable))
	for _, p := range pollable {
		id := p.Signal.SignalID
		methodID := p.Config.MethodID
		interval := p.Config.PollInterval
		seen[id] = true
		prev, ok := s.known[id]
		switch {
		case !ok:
			s.push(s.engine.SignalAdded(methodID, id, interval), "")
		case updated[id] || prev.interval != interval || prev.methodID != methodID:
			d, err := s.engine.SignalUpdated(methodID, id, interval)
			if err != nil {
				slog.Error("coord: engine rejected signal update", "signal_id", id, "error", err)
			}
			s.push(d, "")
		}
		s.known[id] = knownSignal{interval: interval, methodID: methodID}
	}
	for id := range s.known {
		if seen[id] {
			continue
		}
		d, err := s.engine.SignalRemoved(id)
		if err != nil {
			slog.Error("coord: engine rejected signal removal", "signal_id", id, "error", err)
		}
		s.push(d, "")
		delete(s.known, id)
	}
}

// recordUnpollable records a config failure for each unpollable signal whose
// reason is new or changed, and forgets signals that are no longer
// unpollable. The caller holds s.mu.
func (s *Server) recordUnpollable(unpollable []signals.Unpollable) {
	checkpoints := s.store.Checkpoints()
	now := s.clock.Now()
	seen := make(map[string]bool, len(unpollable))
	for _, u := range unpollable {
		seen[u.SignalID] = true
		if prev, ok := s.unpollable[u.SignalID]; ok && prev == u.Reason {
			continue
		}
		s.unpollable[u.SignalID] = u.Reason
		checkpoints.RecordFailure(u.SignalID, s.collectionMethod(u.SignalID), signals.FailureConfig, string(u.Reason), now)
	}
	for id := range s.unpollable {
		if !seen[id] {
			delete(s.unpollable, id)
		}
	}
}

// collectionMethod returns the method in a signal's effective collection
// block (see signals.Store.CollectionMethod), or "" when the signal is absent.
func (s *Server) collectionMethod(signalID string) string {
	sig, err := s.store.Get(signalID)
	if err != nil {
		return ""
	}
	return s.store.CollectionMethod(sig)
}

// Connect implements methodv1.MethodServiceServer.
func (s *Server) Connect(stream grpc.BidiStreamingServer[methodv1.ConnectRequest, methodv1.ConnectResponse]) error {
	pollerID, err := s.authenticate(stream.Context())
	if err != nil {
		return status.Error(codes.Unauthenticated, err.Error())
	}
	methodID := s.pollerMethods[pollerID]
	if methodID == "" {
		return status.Error(codes.PermissionDenied, ErrNoMethod.Error())
	}

	first, err := stream.Recv()
	if err != nil {
		return err
	}
	hello := first.GetHello()
	if hello == nil {
		return status.Error(codes.FailedPrecondition, ErrHelloRequired.Error())
	}
	if helloID := hello.GetMethodId(); helloID != methodID {
		return status.Error(codes.PermissionDenied,
			fmt.Errorf("%w: hello names %q, token is bound to %q", ErrMethodMismatch, helloID, methodID).Error())
	}

	sess := s.open(pollerID, methodID, hello)
	defer s.close(sess)

	recvDone := make(chan error, 1)
	go s.receive(stream, sess, recvDone)

	for {
		select {
		case <-sess.ready:
			if err := sendAll(stream, sess); err != nil {
				return err
			}
		case err := <-recvDone:
			if !errors.Is(err, io.EOF) {
				return err
			}
			// Every request before EOF has been handled; send what it
			// queued before the stream ends.
			return sendAll(stream, sess)
		case <-sess.superseded:
			return status.Error(codes.Aborted, ErrSuperseded.Error())
		}
	}
}

// open registers a new stream for pollerID, replacing any older one, tells
// the Pools the poller connected into methodID's pool, applies the held marks and queues the
// FullAssignment followed by any MarkRejected for a held mark. Pollers whose
// assignment the connection changed are sent an AssignmentChange.
func (s *Server) open(pollerID, methodID string, hello *methodv1.Hello) *session {
	sess := newSession(pollerID)

	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.sessions[pollerID]; ok {
		old.supersede()
	}
	s.sessions[pollerID] = sess

	deltas := s.engine.PollerConnected(methodID, pollerID)
	var rejected []*methodv1.ConnectResponse
	for _, held := range hello.GetHeldMarks() {
		if _, err := s.report(pollerID, held); err != nil {
			rejected = append(rejected, markRejected(held.GetDeviceId(), err))
		}
	}

	ids := s.engine.Assignment(pollerID)
	sess.enqueue(&methodv1.ConnectResponse{
		Payload: &methodv1.ConnectResponse_FullAssignment{
			FullAssignment: &methodv1.FullAssignment{
				Endpoints: s.controllerAssignments(ids),
				Sink:      s.sink,
			},
		},
	})
	for _, r := range rejected {
		sess.enqueue(r)
	}
	// The FullAssignment already describes pollerID's own state.
	s.push(deltas, pollerID)
	return sess
}

// close unregisters sess and, unless a newer stream replaced it, tells the
// Pools the poller disconnected so its grace period starts.
func (s *Server) close(sess *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[sess.pollerID] != sess {
		return
	}
	delete(s.sessions, sess.pollerID)
	deltas, err := s.engine.PollerDisconnected(sess.pollerID)
	if err != nil {
		slog.Error("coord: engine rejected poller disconnect", "poller_id", sess.pollerID, "error", err)
		return
	}
	s.push(deltas, "")
}

// receive handles requests after Hello until the stream's receive side
// ends, then reports why on done.
func (s *Server) receive(stream grpc.BidiStreamingServer[methodv1.ConnectRequest, methodv1.ConnectResponse], sess *session, done chan<- error) {
	for {
		req, err := stream.Recv()
		if err != nil {
			done <- err
			return
		}
		switch {
		case req.GetMarkReport() != nil:
			s.pollSucceeded(sess, req.GetMarkReport())
		case req.GetCollectFailure() != nil:
			s.pollFailed(sess, req.GetCollectFailure())
		default:
			slog.Warn("coord: ignoring unexpected request after Hello", "poller_id", sess.pollerID)
		}
	}
}

// pollSucceeded applies a MarkReport and records the successful poll, silent
// when the mark did not advance; a rejected mark is answered with
// MarkRejected and not recorded.
func (s *Server) pollSucceeded(sess *session, r *methodv1.MarkReport) {
	advanced, err := s.report(sess.pollerID, r)
	if err != nil {
		sess.enqueue(markRejected(r.GetDeviceId(), err))
		return
	}
	s.store.Checkpoints().RecordSuccess(r.GetDeviceId(), s.collectionMethod(r.GetDeviceId()), advanced, s.clock.Now())
}

// pollFailed records a CollectFailure from the poller holding the signal; from
// any other poller it is answered with MarkRejected and not recorded.
func (s *Server) pollFailed(sess *session, f *methodv1.CollectFailure) {
	signalID := f.GetDeviceId()
	if !(EngineOwners{Engine: s.engine}).Holds(sess.pollerID, signalID) {
		err := fmt.Errorf("coord: poll failure from poller %s for signal %s: %w", sess.pollerID, signalID, marks.ErrNotOwner)
		sess.enqueue(markRejected(signalID, err))
		return
	}
	at := s.clock.Now()
	if t := timeFromProto(f.GetAt()); t != nil {
		at = *t
	}
	s.store.Checkpoints().RecordFailure(signalID, s.collectionMethod(signalID), signals.FailurePoll, f.GetReason(), at)
}

// report applies one mark through the marks Policy and returns whether it
// advanced the stored mark. A mark that is not later than the stored one is
// not an error. The mark is kept under the signal's collection method, which
// the core reads from the signal; the poller does not send it.
func (s *Server) report(pollerID string, r *methodv1.MarkReport) (bool, error) {
	id := r.GetDeviceId()
	return s.marks.Report(pollerID, id, s.collectionMethod(id), highWaterMarkFromProto(r.GetMark()))
}

// sendAll sends everything queued on sess, in order.
func sendAll(stream grpc.BidiStreamingServer[methodv1.ConnectRequest, methodv1.ConnectResponse], sess *session) error {
	for _, resp := range sess.take() {
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
	return nil
}

// push queues an AssignmentChange for every poller in deltas that has a live
// stream, except skip. The caller holds s.mu.
func (s *Server) push(deltas assign.Deltas, skip string) {
	for pollerID, d := range deltas {
		if pollerID == skip {
			continue
		}
		sess, ok := s.sessions[pollerID]
		if !ok {
			continue
		}
		upserted := make([]string, 0, len(d.Added)+len(d.Updated))
		upserted = append(upserted, d.Added...)
		upserted = append(upserted, d.Updated...)
		if len(upserted) == 0 && len(d.Removed) == 0 {
			continue
		}
		sess.enqueue(&methodv1.ConnectResponse{
			Payload: &methodv1.ConnectResponse_AssignmentChange{
				AssignmentChange: &methodv1.AssignmentChange{
					Upserted: s.controllerAssignments(upserted),
					Removed:  d.Removed,
				},
			},
		})
	}
}

// authenticate resolves the stream's bearer token to a poller id. The token
// is never logged or echoed in the error.
func (s *Server) authenticate(ctx context.Context) (string, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return "", ErrUnauthenticated
	}
	values := md.Get(authorizationKey)
	if len(values) != 1 {
		return "", ErrUnauthenticated
	}
	v := values[0]
	if len(v) <= len(bearerScheme) || !strings.EqualFold(v[:len(bearerScheme)], bearerScheme) {
		return "", ErrUnauthenticated
	}
	token := strings.TrimSpace(v[len(bearerScheme):])
	id, ok := s.identities.PollerID(token)
	if !ok {
		return "", ErrUnauthenticated
	}
	return id, nil
}
