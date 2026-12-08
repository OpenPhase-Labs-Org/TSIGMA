// Package maxtimetest provides an httptest stand-in for a Q-Free MaxTime
// controller's event log endpoint. It is a non-test package imported only by
// _test files; production code must never import it.
//
// It must not import package maxtime: maxtime's internal tests import this
// package, so doing so would be an import cycle.
package maxtimetest

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// FullLogPath is the only path the fake controller serves.
const FullLogPath = "/v1/asclog/xml/full"

// stampLayout is a copy of maxtime's unexported controller stamp layout. The
// copy is unavoidable: importing maxtime from here would be an import cycle.
const stampLayout = "01-02-2006 15:04:05.0"

// malformedBody is neither valid XML nor valid JSON.
const malformedBody = "this is not xml or json <EventResponses><Event ID=\"1\" [{\"ID\":"

// Event is one controller log entry. Stamp is controller local time in the
// layout MM-DD-YYYY HH:MM:SS.t.
type Event struct {
	ID    uint64
	Stamp string
	Code  uint32
	Param uint32
}

// Request is one request the fake controller received.
type Request struct {
	Path   string
	Query  url.Values
	Header http.Header
}

// Controller is an httptest MaxTime controller. It is safe for concurrent use.
type Controller struct {
	srv  *httptest.Server
	done chan struct{}

	mu        sync.Mutex
	events    []Event
	requests  []Request
	status    int
	hang      bool
	malformed bool
}

// New starts a fake controller on 127.0.0.1. It is closed by t.Cleanup.
func New(t testing.TB) *Controller {
	t.Helper()
	c := &Controller{done: make(chan struct{})}
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	if _, ok := c.srv.Listener.Addr().(*net.TCPAddr); !ok {
		c.srv.Close()
		t.Fatalf("maxtimetest: listener address %v is not TCP", c.srv.Listener.Addr())
	}
	t.Cleanup(func() {
		close(c.done)
		c.srv.Close()
	})
	return c
}

// Host is the controller's host, always "127.0.0.1".
func (c *Controller) Host() string { return "127.0.0.1" }

// Port is the controller's TCP port.
func (c *Controller) Port() int {
	addr, ok := c.srv.Listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0
	}
	return addr.Port
}

// URL is the controller's base URL, e.g. http://127.0.0.1:12345.
func (c *Controller) URL() string { return c.srv.URL }

// Add appends events to the controller's log.
func (c *Controller) Add(events ...Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, events...)
}

// Requests returns a copy of every request received, in arrival order.
func (c *Controller) Requests() []Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Request, len(c.requests))
	for i, r := range c.requests {
		out[i] = Request{Path: r.Path, Query: cloneValues(r.Query), Header: r.Header.Clone()}
	}
	return out
}

// SetStatus makes the controller answer with code. 0 restores normal 200s.
func (c *Controller) SetStatus(code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status = code
}

// SetHang makes the controller block each request until its context ends.
func (c *Controller) SetHang(hang bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hang = hang
}

// SetMalformed makes the controller answer with a body that is neither
// valid XML nor valid JSON.
func (c *Controller) SetMalformed(malformed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.malformed = malformed
}

func (c *Controller) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.requests = append(c.requests, Request{
		Path:   r.URL.Path,
		Query:  cloneValues(r.URL.Query()),
		Header: r.Header.Clone(),
	})
	status, hang, malformed := c.status, c.hang, c.malformed
	events := append([]Event(nil), c.events...)
	c.mu.Unlock()

	if r.URL.Path != FullLogPath {
		http.NotFound(w, r)
		return
	}
	if hang {
		select {
		case <-r.Context().Done():
		case <-c.done:
		}
		return
	}
	if status != 0 && status != http.StatusOK {
		http.Error(w, http.StatusText(status), status)
		return
	}

	q := r.URL.Query()
	asJSON := q.Get("type") == "json"
	if q.Has("since") {
		since, err := time.ParseInLocation(stampLayout, q.Get("since"), time.UTC)
		if err != nil {
			http.Error(w, "bad since", http.StatusBadRequest)
			return
		}
		events = after(events, since)
	}

	var body []byte
	var err error
	switch {
	case malformed:
		body = []byte(malformedBody)
	case asJSON:
		body, err = jsonBody(events)
	default:
		body, err = xmlBody(events)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if asJSON {
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "application/xml")
	}
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		if _, err := w.Write(body); err != nil {
			return
		}
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	gz := gzip.NewWriter(w)
	if _, err := gz.Write(body); err != nil {
		return
	}
	if err := gz.Close(); err != nil {
		return
	}
}

// after keeps events whose stamp is strictly after since, both read as wall
// clock. An event whose stamp does not parse is kept, so tests can serve bad
// stamps to a decoder.
func after(events []Event, since time.Time) []Event {
	var out []Event
	for _, e := range events {
		ts, err := time.ParseInLocation(stampLayout, e.Stamp, time.UTC)
		if err != nil || ts.After(since) {
			out = append(out, e)
		}
	}
	return out
}

func xmlBody(events []Event) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("<EventResponses><EventResponse>")
	for _, e := range events {
		var stamp bytes.Buffer
		if err := xml.EscapeText(&stamp, []byte(e.Stamp)); err != nil {
			return nil, fmt.Errorf("maxtimetest: escape stamp: %w", err)
		}
		fmt.Fprintf(&b, `<Event ID="%d" TimeStamp="%s" EventTypeID="%d" Parameter="%d"/>`,
			e.ID, stamp.String(), e.Code, e.Param)
	}
	b.WriteString("</EventResponse></EventResponses>")
	return b.Bytes(), nil
}

type jsonEvent struct {
	ID          uint64 `json:"ID"`
	Timestamp   string `json:"Timestamp"`
	EventTypeID uint32 `json:"EventTypeID"`
	Parameter   uint32 `json:"Parameter"`
}

func jsonBody(events []Event) ([]byte, error) {
	out := make([]jsonEvent, 0, len(events))
	for _, e := range events {
		out = append(out, jsonEvent{ID: e.ID, Timestamp: e.Stamp, EventTypeID: e.Code, Parameter: e.Param})
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("maxtimetest: marshal json: %w", err)
	}
	return b, nil
}

func cloneValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}
