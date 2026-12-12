package coord

import (
	"sync"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
)

// session is one live Connect stream. Responses are queued without
// blocking, so the Server can push changes while holding its lock; the
// stream's own goroutine sends them in order.
type session struct {
	pollerID string

	mu      sync.Mutex
	pending []*methodv1.ConnectResponse

	// ready has capacity 1 and is signalled whenever pending grows.
	ready chan struct{}
	// superseded is closed when a newer stream for the same poller
	// replaces this one.
	superseded chan struct{}
	closeOnce  sync.Once
}

func newSession(pollerID string) *session {
	return &session{
		pollerID:   pollerID,
		ready:      make(chan struct{}, 1),
		superseded: make(chan struct{}),
	}
}

// enqueue appends resp to the send queue and wakes the sender.
func (ss *session) enqueue(resp *methodv1.ConnectResponse) {
	ss.mu.Lock()
	ss.pending = append(ss.pending, resp)
	ss.mu.Unlock()
	select {
	case ss.ready <- struct{}{}:
	default:
	}
}

// take removes and returns everything queued so far.
func (ss *session) take() []*methodv1.ConnectResponse {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	out := ss.pending
	ss.pending = nil
	return out
}

// supersede marks the session replaced by a newer stream; it is safe to call
// more than once.
func (ss *session) supersede() {
	ss.closeOnce.Do(func() { close(ss.superseded) })
}
