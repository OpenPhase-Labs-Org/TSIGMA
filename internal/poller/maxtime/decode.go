// Package maxtime decodes and polls Q-Free MaxTime controller event logs.
package maxtime

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/poller"
)

// ErrMalformed reports a body that is not valid MaxTime XML or JSON.
var ErrMalformed = errors.New("maxtime: malformed body")

// ErrUnknownFormat reports a format other than FormatXML or FormatJSON.
var ErrUnknownFormat = errors.New("maxtime: unknown format")

// Response formats, the collection key `format`.
const (
	FormatXML  = "xml"
	FormatJSON = "json"
)

// Field names of one event. XML spells the time TimeStamp, JSON Timestamp.
const (
	fieldID        = "ID"
	fieldCode      = "EventTypeID"
	fieldParam     = "Parameter"
	fieldXMLStamp  = "TimeStamp"
	fieldJSONStamp = "Timestamp"
	xmlEventName   = "Event"
)

// Fall-back drop window: with IDs rising, a local time drop in this range
// marks the start of the repeated hour.
const (
	dropMin = 50 * time.Minute
	dropMax = 70 * time.Minute
)

// futureSlack is how far past now a repeated stamp may be, read as
// standard time, before it is taken as daylight instead.
const futureSlack = time.Minute

// Event is one decoded controller event. It is bus.Event, so decoded events
// go to bus.Build without a copy.
type Event = bus.Event

// Failure is one event that could not be decoded. It is poller.Failure, so
// the SDK publishes it without a copy.
type Failure = poller.Failure

// rawFields is one event's fields as text, before conversion.
type rawFields struct {
	raw   string
	id    string
	stamp string
	code  string
	param string
	has   map[string]bool
}

// parsed is one event with its local wall-clock reading not yet resolved.
type parsed struct {
	seq   uint64
	wall  time.Time
	code  uint32
	param uint32
}

// Decode decodes a MaxTime event log body in format (FormatXML or
// FormatJSON). Local stamps are read in loc; now is the poll time and
// only settles a repeated fall-back stamp. Events come back in ID order;
// a single event that cannot be decoded comes back as a Failure and the
// rest are kept. A body that cannot be parsed as a whole returns an error
// wrapping ErrMalformed and no events.
func Decode(body []byte, format string, loc *time.Location, now time.Time) ([]Event, []Failure, error) {
	var (
		raws []rawFields
		err  error
	)
	switch format {
	case FormatXML:
		raws, err = splitXML(body)
	case FormatJSON:
		raws, err = splitJSON(body)
	default:
		return nil, nil, fmt.Errorf("%w: %q", ErrUnknownFormat, format)
	}
	if err != nil {
		return nil, nil, err
	}
	var (
		items    []parsed
		failures []Failure
	)
	for _, r := range raws {
		p, reason := r.parse(format)
		if reason != "" {
			failures = append(failures, Failure{Raw: r.raw, Reason: reason})
			continue
		}
		items = append(items, p)
	}
	slices.SortStableFunc(items, func(a, b parsed) int {
		switch {
		case a.seq < b.seq:
			return -1
		case a.seq > b.seq:
			return 1
		}
		return 0
	})
	return resolve(items, loc, now), failures, nil
}

// splitXML walks the XML body and returns each Event element's fields.
func splitXML(body []byte) ([]rawFields, error) {
	d := xml.NewDecoder(bytes.NewReader(body))
	var (
		out     []rawFields
		sawRoot bool
	)
	for {
		start := d.InputOffset()
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: xml: %w", ErrMalformed, err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		sawRoot = true
		if se.Name.Local != xmlEventName {
			continue
		}
		r := rawFields{
			raw: strings.TrimSpace(string(body[start:d.InputOffset()])),
			has: map[string]bool{},
		}
		for _, a := range se.Attr {
			r.set(a.Name.Local, a.Value, fieldXMLStamp)
		}
		out = append(out, r)
	}
	if !sawRoot {
		return nil, fmt.Errorf("%w: xml: no root element", ErrMalformed)
	}
	return out, nil
}

// splitJSON parses the JSON array body and returns each element's fields.
func splitJSON(body []byte) ([]rawFields, error) {
	var elems []json.RawMessage
	if err := json.Unmarshal(body, &elems); err != nil {
		return nil, fmt.Errorf("%w: json: %w", ErrMalformed, err)
	}
	if elems == nil && !bytes.Equal(bytes.TrimSpace(body), []byte("[]")) {
		return nil, fmt.Errorf("%w: json: body is not an array", ErrMalformed)
	}
	out := make([]rawFields, 0, len(elems))
	for _, e := range elems {
		r := rawFields{raw: string(e), has: map[string]bool{}}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(e, &obj); err != nil {
			r.has = nil
			out = append(out, r)
			continue
		}
		for k, v := range obj {
			r.setJSON(k, v)
		}
		out = append(out, r)
	}
	return out, nil
}

// set records one field's text under its canonical name. stampName is the
// format's spelling of the time field.
func (r *rawFields) set(name, value, stampName string) {
	switch name {
	case fieldID:
		r.id = value
	case stampName:
		r.stamp = value
		name = fieldXMLStamp
	case fieldCode:
		r.code = value
	case fieldParam:
		r.param = value
	default:
		return
	}
	r.has[name] = true
}

// setJSON records one JSON member. The time must be a JSON string and the
// numbers JSON numbers; anything else is left unset so it fails parse.
func (r *rawFields) setJSON(name string, v json.RawMessage) {
	if name == fieldJSONStamp {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return
		}
		r.set(name, s, fieldJSONStamp)
		return
	}
	text := strings.TrimSpace(string(v))
	if text == "" || text[0] < '0' || text[0] > '9' {
		return
	}
	r.set(name, text, fieldJSONStamp)
}

// parse converts the fields, returning a non-empty reason when the event
// is missing a field or a field does not parse.
func (r rawFields) parse(format string) (parsed, string) {
	if r.has == nil {
		return parsed{}, format + " event is not an object"
	}
	var p parsed
	id, err := strconv.ParseUint(r.id, 10, 64)
	if !r.has[fieldID] || err != nil {
		return parsed{}, fieldReason(fieldID, r.has[fieldID], err)
	}
	p.seq = id
	wall, err := parseWall(r.stamp)
	if !r.has[fieldXMLStamp] || err != nil {
		return parsed{}, fieldReason("time stamp", r.has[fieldXMLStamp], err)
	}
	p.wall = wall
	code, err := strconv.ParseUint(r.code, 10, 32)
	if !r.has[fieldCode] || err != nil {
		return parsed{}, fieldReason(fieldCode, r.has[fieldCode], err)
	}
	p.code = uint32(code)
	param, err := strconv.ParseUint(r.param, 10, 32)
	if !r.has[fieldParam] || err != nil {
		return parsed{}, fieldReason(fieldParam, r.has[fieldParam], err)
	}
	p.param = uint32(param)
	return p, ""
}

// fieldReason describes why one field failed.
func fieldReason(field string, present bool, err error) string {
	if !present {
		return "missing or invalid " + field
	}
	return fmt.Sprintf("invalid %s: %v", field, err)
}

// resolve converts each event's local reading to UTC. items are in ID
// order. A repeated fall-back reading takes the daylight offset before
// the first ~1 h time drop in the response and the standard offset from
// it on; with no drop it takes the offset in force at now, except that a
// standard reading more than futureSlack after now is daylight.
func resolve(items []parsed, loc *time.Location, now time.Time) []Event {
	drop := len(items)
	for i := 1; i < len(items); i++ {
		d := items[i-1].wall.Sub(items[i].wall)
		if d >= dropMin && d <= dropMax {
			drop = i
			break
		}
	}
	hasDrop := drop < len(items)
	out := make([]Event, 0, len(items))
	for i, it := range items {
		t := toUTC(it.wall, loc, func(daylight, standard time.Time) time.Time {
			if hasDrop {
				if i < drop {
					return daylight
				}
				return standard
			}
			shift, ok := fallBackAfter(loc, daylight, standard)
			if !ok || now.Before(shift) {
				return daylight
			}
			if standard.Sub(now) > futureSlack {
				return daylight
			}
			return standard
		})
		out = append(out, Event{Sequence: it.seq, Time: t, Code: it.code, Param: it.param})
	}
	return out
}

// toUTC converts wall-clock reading w in loc to a UTC instant. A repeated
// reading is settled by pick; a reading in a spring-forward gap takes
// Go's normal shift forward.
func toUTC(w time.Time, loc *time.Location, pick func(daylight, standard time.Time) time.Time) time.Time {
	c := wallCandidates(w, loc)
	switch len(c) {
	case 1:
		return c[0].UTC()
	case 2:
		return pick(c[0], c[1]).UTC()
	}
	return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), loc).UTC()
}
