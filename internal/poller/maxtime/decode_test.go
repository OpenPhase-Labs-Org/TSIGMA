package maxtime

// ASSUMPTIONS:
// - The decoder is `Decode(body []byte, format string, loc *time.Location, now time.Time) ([]Event, []Failure, error)`.
// - `format` is the plain string "xml" or "json", the collection key value.
// - `Event` is a plain struct with fields `Sequence uint64`, `Time time.Time` (UTC), `Code uint32`, `Param uint32`.
// - The per-event failure type is `Failure` with fields `Raw string` (that event's raw text) and `Reason string`.
// - The malformed-input sentinel is `ErrMalformed`, wrapped with %w and checked with errors.Is.
// - The returned events are sorted by Sequence (the MaxTime ID) ascending.
// - A failure's Raw text contains the event's own attribute or field values as they appear in the body.
// - The real-sample falsifier decodes with America/New_York (the GDOT controllers' zone) and pairs
//   asclog_X.xml with asclog_X.json by file stem.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type mtStamp struct {
	id    uint64
	stamp string
	code  uint32
	param uint32
}

func mtLoadNY(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation(%q) error = %v, want nil", "America/New_York", err)
	}
	return loc
}

func mtXMLBody(evs []mtStamp) []byte {
	parts := make([]string, 0, len(evs))
	for _, e := range evs {
		parts = append(parts, fmt.Sprintf(`<Event ID="%d" TimeStamp="%s" EventTypeID="%d" Parameter="%d"/>`,
			e.id, e.stamp, e.code, e.param))
	}
	return []byte("<EventResponses><EventResponse>" + strings.Join(parts, "") + "</EventResponse></EventResponses>")
}

func mtJSONBody(evs []mtStamp) []byte {
	parts := make([]string, 0, len(evs))
	for _, e := range evs {
		parts = append(parts, fmt.Sprintf(`{"Parameter":%d,"Timestamp":"%s","EventTypeID":%d,"ID":%d}`,
			e.param, e.stamp, e.code, e.id))
	}
	return []byte("[" + strings.Join(parts, ",") + "]")
}

func mtBody(format string, evs []mtStamp) []byte {
	if format == "json" {
		return mtJSONBody(evs)
	}
	return mtXMLBody(evs)
}

var mtFormats = []string{"xml", "json"}

func mtUTC(h, m, s, nsec int) time.Time {
	return time.Date(2026, 11, 1, h, m, s, nsec, time.UTC)
}

func TestDecodeXMLFields(t *testing.T) {
	loc := mtLoadNY(t)
	now := time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)
	body := []byte(`<EventResponses><EventResponse>` +
		`<Event ID="23521528" TimeStamp="12-06-2026 15:47:23.0" EventTypeID="15" Parameter="6"/>` +
		`<Event ID="23521546" TimeStamp="12-06-2026 15:47:29.6" EventTypeID="43" Parameter="2"/>` +
		`</EventResponse></EventResponses>`)
	events, failures, err := Decode(body, "xml", loc, now)
	if err != nil {
		t.Fatalf("Decode(xml) error = %v, want nil", err)
	}
	if len(failures) != 0 {
		t.Fatalf("Decode(xml) failures = %+v, want none", failures)
	}
	want := []Event{
		{Sequence: 23521528, Time: time.Date(2026, 12, 6, 20, 47, 23, 0, time.UTC), Code: 15, Param: 6},
		{Sequence: 23521546, Time: time.Date(2026, 12, 6, 20, 47, 29, 600000000, time.UTC), Code: 43, Param: 2},
	}
	if len(events) != len(want) {
		t.Fatalf("Decode(xml) = %d events, want %d", len(events), len(want))
	}
	for i, w := range want {
		g := events[i]
		if g.Sequence != w.Sequence || g.Code != w.Code || g.Param != w.Param || !g.Time.Equal(w.Time) {
			t.Errorf("event %d = %+v, want %+v", i, g, w)
		}
		if g.Time.Location() != time.UTC {
			t.Errorf("event %d location = %v, want UTC", i, g.Time.Location())
		}
	}
}

func TestDecodeJSONFields(t *testing.T) {
	loc := mtLoadNY(t)
	now := time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)
	body := []byte(`[{"Parameter":2,"Timestamp":"12-06-2026 15:47:29.6","EventTypeID":43,"ID":23521546},` +
		`{"Parameter":6,"Timestamp":"12-06-2026 15:47:23.0","EventTypeID":15,"ID":23521528}]`)
	events, failures, err := Decode(body, "json", loc, now)
	if err != nil {
		t.Fatalf("Decode(json) error = %v, want nil", err)
	}
	if len(failures) != 0 {
		t.Fatalf("Decode(json) failures = %+v, want none", failures)
	}
	want := []Event{
		{Sequence: 23521528, Time: time.Date(2026, 12, 6, 20, 47, 23, 0, time.UTC), Code: 15, Param: 6},
		{Sequence: 23521546, Time: time.Date(2026, 12, 6, 20, 47, 29, 600000000, time.UTC), Code: 43, Param: 2},
	}
	if len(events) != len(want) {
		t.Fatalf("Decode(json) = %d events, want %d", len(events), len(want))
	}
	for i, w := range want {
		g := events[i]
		if g.Sequence != w.Sequence || g.Code != w.Code || g.Param != w.Param || !g.Time.Equal(w.Time) {
			t.Errorf("event %d = %+v, want %+v", i, g, w)
		}
		if g.Time.Location() != time.UTC {
			t.Errorf("event %d location = %v, want UTC", i, g.Time.Location())
		}
	}
}

func TestDecodeKeepsLargeValues(t *testing.T) {
	loc := mtLoadNY(t)
	now := time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)
	evs := []mtStamp{{id: 7, stamp: "12-06-2026 15:47:23.0", code: 300, param: 70000}}
	for _, format := range mtFormats {
		t.Run(format, func(t *testing.T) {
			events, failures, err := Decode(mtBody(format, evs), format, loc, now)
			if err != nil {
				t.Fatalf("Decode(%s) error = %v, want nil", format, err)
			}
			if len(failures) != 0 {
				t.Fatalf("Decode(%s) failures = %+v, want none", format, failures)
			}
			if len(events) != 1 {
				t.Fatalf("Decode(%s) = %d events, want 1", format, len(events))
			}
			if events[0].Code != 300 || events[0].Param != 70000 {
				t.Errorf("Decode(%s) code, param = %d, %d, want 300, 70000", format, events[0].Code, events[0].Param)
			}
		})
	}
}

func TestDecodeSortsByID(t *testing.T) {
	loc := mtLoadNY(t)
	now := time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)
	evs := []mtStamp{
		{id: 42, stamp: "12-06-2026 15:47:25.0", code: 1, param: 3},
		{id: 40, stamp: "12-06-2026 15:47:23.0", code: 1, param: 1},
		{id: 43, stamp: "12-06-2026 15:47:26.0", code: 1, param: 4},
		{id: 41, stamp: "12-06-2026 15:47:24.0", code: 1, param: 2},
	}
	for _, format := range mtFormats {
		t.Run(format, func(t *testing.T) {
			events, failures, err := Decode(mtBody(format, evs), format, loc, now)
			if err != nil {
				t.Fatalf("Decode(%s) error = %v, want nil", format, err)
			}
			if len(failures) != 0 {
				t.Fatalf("Decode(%s) failures = %+v, want none", format, failures)
			}
			if len(events) != 4 {
				t.Fatalf("Decode(%s) = %d events, want 4", format, len(events))
			}
			for i, e := range events {
				wantID := uint64(40 + i)
				if e.Sequence != wantID {
					t.Errorf("events[%d].Sequence = %d, want %d", i, e.Sequence, wantID)
				}
				if e.Param != uint32(i+1) {
					t.Errorf("events[%d].Param = %d, want %d", i, e.Param, i+1)
				}
			}
		})
	}
}

func TestDecodeEmptyBodies(t *testing.T) {
	loc := mtLoadNY(t)
	now := time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		format string
		body   string
	}{
		{name: "empty EventResponses", format: "xml", body: `<EventResponses/>`},
		{name: "empty EventResponse", format: "xml", body: `<EventResponses><EventResponse></EventResponse></EventResponses>`},
		{name: "self-closed EventResponse", format: "xml", body: `<EventResponses><EventResponse/></EventResponses>`},
		{name: "empty array", format: "json", body: `[]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events, failures, err := Decode([]byte(tc.body), tc.format, loc, now)
			if err != nil {
				t.Fatalf("Decode(%q) error = %v, want nil", tc.body, err)
			}
			if len(events) != 0 {
				t.Errorf("Decode(%q) = %d events, want 0", tc.body, len(events))
			}
			if len(failures) != 0 {
				t.Errorf("Decode(%q) failures = %+v, want none", tc.body, failures)
			}
		})
	}
}

func TestDecodeMalformedErrors(t *testing.T) {
	loc := mtLoadNY(t)
	now := time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		format string
		body   string
	}{
		{name: "xml unclosed", format: "xml", body: `<EventResponses><EventResponse><Event ID="1" TimeStamp="12-06-2026 15:47:23.0" EventTypeID="15" Parameter="6"/>`},
		{name: "xml mismatched", format: "xml", body: `<EventResponses><EventResponse></EventResponses>`},
		{name: "json truncated", format: "json", body: `[{"Parameter":2,"Timestamp":"12-06-2026 15:47:29.6","EventTypeID":43,"ID":2`},
		{name: "json garbage", format: "json", body: `not json`},
		{name: "json unclosed array", format: "json", body: `[{"Parameter":2,"Timestamp":"12-06-2026 15:47:29.6","EventTypeID":43,"ID":2},`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events, _, err := Decode([]byte(tc.body), tc.format, loc, now)
			if err == nil {
				t.Fatalf("Decode(%q) error = nil, want ErrMalformed", tc.body)
			}
			if !errors.Is(err, ErrMalformed) {
				t.Errorf("Decode(%q) error = %v, want errors.Is ErrMalformed", tc.body, err)
			}
			if len(events) != 0 {
				t.Errorf("Decode(%q) = %d events, want 0", tc.body, len(events))
			}
		})
	}
}

func mtCheckBadEvents(t *testing.T, format string, body []byte, markers []string) {
	t.Helper()
	loc := mtLoadNY(t)
	now := time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)
	events, failures, err := Decode(body, format, loc, now)
	if err != nil {
		t.Fatalf("Decode(%s) error = %v, want nil", format, err)
	}
	if len(events) != 2 {
		t.Fatalf("Decode(%s) = %d events, want 2 (the good ones)", format, len(events))
	}
	if events[0].Sequence != 9000 || events[1].Sequence != 9999 {
		t.Errorf("Decode(%s) kept IDs %d, %d, want 9000, 9999", format, events[0].Sequence, events[1].Sequence)
	}
	if len(failures) != len(markers) {
		t.Fatalf("Decode(%s) = %d failures, want %d: %+v", format, len(failures), len(markers), failures)
	}
	for _, f := range failures {
		if f.Raw == "" {
			t.Errorf("failure %+v has empty Raw", f)
		}
		if f.Reason == "" {
			t.Errorf("failure %+v has empty Reason", f)
		}
	}
	for _, m := range markers {
		found := false
		for _, f := range failures {
			if strings.Contains(f.Raw, m) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("no failure Raw contains %q: %+v", m, failures)
		}
	}
}

func TestDecodeXMLBadEventKept(t *testing.T) {
	body := []byte(`<EventResponses><EventResponse>` +
		`<Event ID="9000" TimeStamp="12-06-2026 15:47:23.0" EventTypeID="15" Parameter="6"/>` +
		`<Event TimeStamp="12-06-2026 15:47:24.1" EventTypeID="15" Parameter="6"/>` +
		`<Event ID="x9102" TimeStamp="12-06-2026 15:47:24.2" EventTypeID="15" Parameter="6"/>` +
		`<Event ID="9103" TimeStamp="13-45-2026 99:00:00.0" EventTypeID="15" Parameter="6"/>` +
		`<Event ID="9104" EventTypeID="15" Parameter="6"/>` +
		`<Event ID="9105" TimeStamp="12-06-2026 15:47:24.5" EventTypeID="abc" Parameter="6"/>` +
		`<Event ID="9106" TimeStamp="12-06-2026 15:47:24.6" Parameter="6"/>` +
		`<Event ID="9107" TimeStamp="12-06-2026 15:47:24.7" EventTypeID="15" Parameter="p9"/>` +
		`<Event ID="9108" TimeStamp="12-06-2026 15:47:24.8" EventTypeID="15"/>` +
		`<Event ID="9999" TimeStamp="12-06-2026 15:47:25.0" EventTypeID="15" Parameter="6"/>` +
		`</EventResponse></EventResponses>`)
	markers := []string{"15:47:24.1", "x9102", "9103", "9104", "9105", "9106", "9107", "9108"}
	mtCheckBadEvents(t, "xml", body, markers)
}

func TestDecodeJSONBadEventKept(t *testing.T) {
	body := []byte(`[` +
		`{"Parameter":6,"Timestamp":"12-06-2026 15:47:23.0","EventTypeID":15,"ID":9000},` +
		`{"Parameter":6,"Timestamp":"12-06-2026 15:47:24.1","EventTypeID":15},` +
		`{"Parameter":6,"Timestamp":"12-06-2026 15:47:24.2","EventTypeID":15,"ID":"x9102"},` +
		`{"Parameter":6,"Timestamp":"13-45-2026 99:00:00.0","EventTypeID":15,"ID":9103},` +
		`{"Parameter":6,"EventTypeID":15,"ID":9104},` +
		`{"Parameter":6,"Timestamp":"12-06-2026 15:47:24.5","EventTypeID":"abc","ID":9105},` +
		`{"Parameter":6,"Timestamp":"12-06-2026 15:47:24.6","ID":9106},` +
		`{"Parameter":"p9","Timestamp":"12-06-2026 15:47:24.7","EventTypeID":15,"ID":9107},` +
		`{"Timestamp":"12-06-2026 15:47:24.8","EventTypeID":15,"ID":9108},` +
		`{"Parameter":6,"Timestamp":"12-06-2026 15:47:25.0","EventTypeID":15,"ID":9999}` +
		`]`)
	markers := []string{"15:47:24.1", "x9102", "9103", "9104", "9105", "9106", "9107", "9108"}
	mtCheckBadEvents(t, "json", body, markers)
}

var mtFallBackEvents = []mtStamp{
	{id: 100, stamp: "11-01-2026 01:58:00.0", code: 1, param: 1},
	{id: 101, stamp: "11-01-2026 01:59:59.9", code: 1, param: 1},
	{id: 102, stamp: "11-01-2026 01:00:00.5", code: 1, param: 1},
	{id: 103, stamp: "11-01-2026 01:01:00.0", code: 1, param: 1},
}

var mtFallBackWant = map[uint64]time.Time{
	100: mtUTC(5, 58, 0, 0),
	101: mtUTC(5, 59, 59, 900000000),
	102: mtUTC(6, 0, 0, 500000000),
	103: mtUTC(6, 1, 0, 0),
}

func TestDecodeFallBackDrop(t *testing.T) {
	loc := mtLoadNY(t)
	now := mtUTC(6, 5, 0, 0)
	orders := [][]int{{0, 1, 2, 3}, {3, 1, 0, 2}, {2, 3, 0, 1}, {3, 2, 1, 0}}
	for _, format := range mtFormats {
		for _, order := range orders {
			evs := make([]mtStamp, 0, len(order))
			for _, i := range order {
				evs = append(evs, mtFallBackEvents[i])
			}
			t.Run(fmt.Sprintf("%s/%v", format, order), func(t *testing.T) {
				events, failures, err := Decode(mtBody(format, evs), format, loc, now)
				if err != nil {
					t.Fatalf("Decode(%s) error = %v, want nil", format, err)
				}
				if len(failures) != 0 {
					t.Fatalf("Decode(%s) failures = %+v, want none", format, failures)
				}
				if len(events) != 4 {
					t.Fatalf("Decode(%s) = %d events, want 4", format, len(events))
				}
				for i, e := range events {
					if e.Sequence != uint64(100+i) {
						t.Errorf("events[%d].Sequence = %d, want %d", i, e.Sequence, 100+i)
					}
					w, ok := mtFallBackWant[e.Sequence]
					if !ok {
						continue
					}
					if !e.Time.Equal(w) {
						t.Errorf("ID %d time = %v, want %v", e.Sequence, e.Time.UTC(), w)
					}
				}
			})
		}
	}
}

func TestDecodeFallBackRepeatable(t *testing.T) {
	loc := mtLoadNY(t)
	now := mtUTC(6, 5, 0, 0)
	for _, format := range mtFormats {
		t.Run(format, func(t *testing.T) {
			body := mtBody(format, mtFallBackEvents)
			first, _, err := Decode(body, format, loc, now)
			if err != nil {
				t.Fatalf("Decode(%s) first error = %v, want nil", format, err)
			}
			second, _, err := Decode(body, format, loc, now)
			if err != nil {
				t.Fatalf("Decode(%s) second error = %v, want nil", format, err)
			}
			if len(first) != len(second) {
				t.Fatalf("Decode(%s) lengths %d, %d, want equal", format, len(first), len(second))
			}
			for i := range first {
				if first[i].Sequence != second[i].Sequence || !first[i].Time.Equal(second[i].Time) {
					t.Errorf("event %d first %+v, second %+v, want identical", i, first[i], second[i])
				}
			}
		})
	}
}

func TestDecodeFallBackNoDrop(t *testing.T) {
	loc := mtLoadNY(t)
	cases := []struct {
		name   string
		now    time.Time
		stamps []string
		want   []time.Time
	}{
		{
			name:   "now before shift is daylight",
			now:    mtUTC(5, 30, 0, 0),
			stamps: []string{"11-01-2026 01:10:00.0", "11-01-2026 01:20:00.0"},
			want:   []time.Time{mtUTC(5, 10, 0, 0), mtUTC(5, 20, 0, 0)},
		},
		{
			name:   "now after shift is standard",
			now:    mtUTC(6, 30, 0, 0),
			stamps: []string{"11-01-2026 01:10:00.0", "11-01-2026 01:20:00.0"},
			want:   []time.Time{mtUTC(6, 10, 0, 0), mtUTC(6, 20, 0, 0)},
		},
		{
			name:   "future as standard is daylight",
			now:    mtUTC(6, 10, 0, 0),
			stamps: []string{"11-01-2026 01:50:00.0"},
			want:   []time.Time{mtUTC(5, 50, 0, 0)},
		},
	}
	for _, tc := range cases {
		for _, format := range mtFormats {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				evs := make([]mtStamp, 0, len(tc.stamps))
				for i, s := range tc.stamps {
					evs = append(evs, mtStamp{id: uint64(200 + i), stamp: s, code: 1, param: 1})
				}
				events, failures, err := Decode(mtBody(format, evs), format, loc, tc.now)
				if err != nil {
					t.Fatalf("Decode(%s) error = %v, want nil", format, err)
				}
				if len(failures) != 0 {
					t.Fatalf("Decode(%s) failures = %+v, want none", format, failures)
				}
				if len(events) != len(tc.want) {
					t.Fatalf("Decode(%s) = %d events, want %d", format, len(events), len(tc.want))
				}
				for i, w := range tc.want {
					if !events[i].Time.Equal(w) {
						t.Errorf("events[%d].Time = %v, want %v", i, events[i].Time.UTC(), w)
					}
				}
			})
		}
	}
}

func TestDecodeFallBackEdgesSingle(t *testing.T) {
	loc := mtLoadNY(t)
	evs := []mtStamp{
		{id: 300, stamp: "11-01-2026 00:59:59.9", code: 1, param: 1},
		{id: 301, stamp: "11-01-2026 02:00:00.0", code: 1, param: 1},
	}
	want := []time.Time{mtUTC(4, 59, 59, 900000000), mtUTC(7, 0, 0, 0)}
	nows := []time.Time{mtUTC(5, 30, 0, 0), mtUTC(6, 5, 0, 0), mtUTC(6, 30, 0, 0), mtUTC(8, 0, 0, 0)}
	for _, format := range mtFormats {
		for _, now := range nows {
			t.Run(format+"/"+now.Format("15:04"), func(t *testing.T) {
				events, failures, err := Decode(mtBody(format, evs), format, loc, now)
				if err != nil {
					t.Fatalf("Decode(%s) error = %v, want nil", format, err)
				}
				if len(failures) != 0 {
					t.Fatalf("Decode(%s) failures = %+v, want none", format, failures)
				}
				if len(events) != len(want) {
					t.Fatalf("Decode(%s) = %d events, want %d", format, len(events), len(want))
				}
				for i, w := range want {
					if !events[i].Time.Equal(w) {
						t.Errorf("events[%d].Time = %v, want %v", i, events[i].Time.UTC(), w)
					}
				}
			})
		}
	}
}

func TestDecodeSpringForwardKept(t *testing.T) {
	loc := mtLoadNY(t)
	now := time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC)
	evs := []mtStamp{
		{id: 400, stamp: "03-08-2026 01:59:59.9", code: 1, param: 1},
		{id: 401, stamp: "03-08-2026 02:30:00.0", code: 1, param: 1},
		{id: 402, stamp: "03-08-2026 03:00:00.0", code: 1, param: 1},
	}
	want := []time.Time{
		time.Date(2026, 3, 8, 1, 59, 59, 900000000, loc),
		time.Date(2026, 3, 8, 2, 30, 0, 0, loc),
		time.Date(2026, 3, 8, 3, 0, 0, 0, loc),
	}
	for _, format := range mtFormats {
		t.Run(format, func(t *testing.T) {
			events, failures, err := Decode(mtBody(format, evs), format, loc, now)
			if err != nil {
				t.Fatalf("Decode(%s) error = %v, want nil", format, err)
			}
			if len(failures) != 0 {
				t.Fatalf("Decode(%s) failures = %+v, want none", format, failures)
			}
			if len(events) != 3 {
				t.Fatalf("Decode(%s) = %d events, want 3", format, len(events))
			}
			for i, w := range want {
				if !events[i].Time.Equal(w) {
					t.Errorf("events[%d].Time = %v, want %v", i, events[i].Time.UTC(), w.UTC())
				}
			}
		})
	}
}

func mtDecodeFile(t *testing.T, path, format string, loc *time.Location, now time.Time) []Event {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v, want nil", path, err)
	}
	events, failures, err := Decode(body, format, loc, now)
	if err != nil {
		t.Fatalf("Decode(%q) error = %v, want nil", path, err)
	}
	if len(failures) != 0 {
		t.Errorf("Decode(%q) = %d failures, want 0; first: %+v", path, len(failures), failures[0])
	}
	for i := 1; i < len(events); i++ {
		if events[i].Sequence != events[i-1].Sequence+1 {
			t.Errorf("Decode(%q) IDs %d then %d, want contiguous +1", path, events[i-1].Sequence, events[i].Sequence)
			break
		}
	}
	return events
}

func TestDecodeRealSamples(t *testing.T) {
	dir := os.Getenv("TSIGMA_MAXTIME_SAMPLES")
	if dir == "" {
		t.Skip("TSIGMA_MAXTIME_SAMPLES unset; real MaxTime captures not available")
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		t.Skipf("TSIGMA_MAXTIME_SAMPLES=%q is not a directory", dir)
	}
	loc := mtLoadNY(t)
	now := time.Now().UTC()
	xmlFiles, err := filepath.Glob(dir + "/asclog_*.xml")
	if err != nil {
		t.Fatalf("Glob(xml) error = %v, want nil", err)
	}
	jsonFiles, err := filepath.Glob(dir + "/asclog_*.json")
	if err != nil {
		t.Fatalf("Glob(json) error = %v, want nil", err)
	}
	jsonByStem := map[string][]Event{}
	for _, p := range jsonFiles {
		jsonByStem[strings.TrimSuffix(p, ".json")] = mtDecodeFile(t, p, "json", loc, now)
	}
	for _, p := range xmlFiles {
		xmlEvents := mtDecodeFile(t, p, "xml", loc, now)
		jsonEvents, ok := jsonByStem[strings.TrimSuffix(p, ".xml")]
		if !ok {
			continue
		}
		byID := make(map[uint64]Event, len(jsonEvents))
		for _, e := range jsonEvents {
			byID[e.Sequence] = e
		}
		for _, x := range xmlEvents {
			j, shared := byID[x.Sequence]
			if !shared {
				continue
			}
			if x.Code != j.Code || x.Param != j.Param || !x.Time.Equal(j.Time) {
				t.Errorf("%s ID %d: xml %+v, json %+v, want equal", p, x.Sequence, x, j)
			}
		}
	}
}
