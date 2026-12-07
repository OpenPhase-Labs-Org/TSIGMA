// ASSUMPTIONS:
// - Fetch returns a nil (empty) body alongside any error, including ErrStatus.
// - The ErrStatus error text contains the decimal status code, e.g. "503".
// - fallBackAfter counts a shift exactly at now as "at or before now", as the brief states.
// - A wrong-typed port (a string) is ErrMissingConfig, like a missing one.
// - Helper names in this file use the "ft" prefix to avoid colliding with other _test files.

package maxtime

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coordv1 "github.com/OpenPhase-Labs-Org/tsigma/gen/tsigma/coord/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/poller/maxtime/maxtimetest"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var ftNow = time.Date(2026, 7, 15, 17, 0, 0, 0, time.UTC)

func ftConfig(c *maxtimetest.Controller) map[string]any {
	return map[string]any{
		"host": c.Host(),
		"port": float64(c.Port()),
		"path": maxtimetest.FullLogPath,
	}
}

func ftAssignment(t *testing.T, cfg map[string]any, mark *time.Time) *coordv1.ControllerAssignment {
	t.Helper()
	s, err := structpb.NewStruct(cfg)
	if err != nil {
		t.Fatalf("structpb.NewStruct: %v", err)
	}
	a := &coordv1.ControllerAssignment{
		SignalId:       "sig-1",
		Method:         "http_pull",
		Config:         s,
		SourceTimezone: "America/New_York",
	}
	if mark != nil {
		a.HighWaterMark = &coordv1.HighWaterMark{LastEventTimestamp: timestamppb.New(*mark)}
	}
	return a
}

func ftOnlyRequest(t *testing.T, c *maxtimetest.Controller) maxtimetest.Request {
	t.Helper()
	reqs := c.Requests()
	if len(reqs) != 1 {
		t.Fatalf("controller got %d requests, want 1", len(reqs))
	}
	return reqs[0]
}

func ftSince(t *testing.T, f Fetcher, mark, now time.Time, zone string) string {
	t.Helper()
	c := maxtimetest.New(t)
	a := ftAssignment(t, ftConfig(c), &mark)
	a.SourceTimezone = zone
	if _, err := f.Fetch(t.Context(), a, now); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	req := ftOnlyRequest(t, c)
	if !req.Query.Has("since") {
		t.Fatalf("query %v has no since", req.Query)
	}
	return req.Query.Get("since")
}

func TestFetchDefaultOverlapValue(t *testing.T) {
	if DefaultOverlap != 100*time.Millisecond {
		t.Fatalf("DefaultOverlap = %v, want 100ms", DefaultOverlap)
	}
}

func TestFetchNoMarkFullLog(t *testing.T) {
	c := maxtimetest.New(t)
	c.Add(maxtimetest.Event{ID: 7, Stamp: "07-15-2026 12:00:00.0", Code: 82, Param: 3})
	body, err := Fetcher{}.Fetch(t.Context(), ftAssignment(t, ftConfig(c), nil), ftNow)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	req := ftOnlyRequest(t, c)
	if req.Path != maxtimetest.FullLogPath {
		t.Errorf("path = %q, want %q", req.Path, maxtimetest.FullLogPath)
	}
	if req.Query.Has("since") {
		t.Errorf("query has since %q with no mark", req.Query.Get("since"))
	}
	want := `<Event ID="7" TimeStamp="07-15-2026 12:00:00.0" EventTypeID="82" Parameter="3"/>`
	if !strings.Contains(string(body), want) {
		t.Errorf("body = %q, want it to contain %q", body, want)
	}
}

func TestFetchGzipRequestedAndInflated(t *testing.T) {
	c := maxtimetest.New(t)
	c.Add(maxtimetest.Event{ID: 1, Stamp: "07-15-2026 12:00:00.0", Code: 1, Param: 2})
	body, err := Fetcher{}.Fetch(t.Context(), ftAssignment(t, ftConfig(c), nil), ftNow)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	req := ftOnlyRequest(t, c)
	if !strings.Contains(req.Header.Get("Accept-Encoding"), "gzip") {
		t.Errorf("Accept-Encoding = %q, want gzip", req.Header.Get("Accept-Encoding"))
	}
	if !strings.HasPrefix(string(body), "<EventResponses>") {
		t.Errorf("body = %q, want inflated XML", body)
	}
}

func TestFetchFormatJSONAddsType(t *testing.T) {
	c := maxtimetest.New(t)
	c.Add(maxtimetest.Event{ID: 4, Stamp: "07-15-2026 12:00:00.0", Code: 10, Param: 5})
	cfg := ftConfig(c)
	cfg["format"] = FormatJSON
	body, err := Fetcher{}.Fetch(t.Context(), ftAssignment(t, cfg, nil), ftNow)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	req := ftOnlyRequest(t, c)
	if got := req.Query.Get("type"); got != "json" {
		t.Errorf("type = %q, want json", got)
	}
	if !strings.HasPrefix(string(body), "[") || !strings.Contains(string(body), `"ID":4`) {
		t.Errorf("body = %q, want a JSON array with ID 4", body)
	}
}

func TestFetchFormatXMLNoType(t *testing.T) {
	cases := []struct {
		name   string
		format any
	}{
		{"xml", FormatXML},
		{"absent", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := maxtimetest.New(t)
			cfg := ftConfig(c)
			if tc.format != nil {
				cfg["format"] = tc.format
			}
			if _, err := (Fetcher{}).Fetch(t.Context(), ftAssignment(t, cfg, nil), ftNow); err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			req := ftOnlyRequest(t, c)
			if req.Query.Has("type") {
				t.Errorf("query has type %q, want none", req.Query.Get("type"))
			}
		})
	}
}

func TestFetchUsesConfigPath(t *testing.T) {
	c := maxtimetest.New(t)
	cfg := ftConfig(c)
	cfg["path"] = "/v1/other"
	body, err := Fetcher{}.Fetch(t.Context(), ftAssignment(t, cfg, nil), ftNow)
	if !errors.Is(err, ErrStatus) {
		t.Fatalf("err = %v, want ErrStatus", err)
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("err = %q, want it to name 404", err.Error())
	}
	if len(body) != 0 {
		t.Errorf("body = %q, want none on error", body)
	}
	if req := ftOnlyRequest(t, c); req.Path != "/v1/other" {
		t.Errorf("path = %q, want /v1/other", req.Path)
	}
}

func TestFetchSinceMarkMinusOverlap(t *testing.T) {
	cases := []struct {
		name string
		zone string
		mark time.Time
		want string
	}{
		{"summer new york", "America/New_York", time.Date(2026, 7, 15, 16, 0, 0, 500_000_000, time.UTC), "07-15-2026 12:00:00.4"},
		{"winter new york", "America/New_York", time.Date(2026, 1, 15, 17, 0, 0, 0, time.UTC), "01-15-2026 11:59:59.9"},
		{"chicago zone", "America/Chicago", time.Date(2026, 7, 15, 16, 0, 0, 500_000_000, time.UTC), "07-15-2026 11:00:00.4"},
		{"truncates hundredths", "America/New_York", time.Date(2026, 7, 15, 16, 0, 0, 570_000_000, time.UTC), "07-15-2026 12:00:00.4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ftSince(t, Fetcher{}, tc.mark, ftNow, tc.zone); got != tc.want {
				t.Errorf("since = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFetchSinceCustomOverlap(t *testing.T) {
	mark := time.Date(2026, 7, 15, 16, 0, 5, 0, time.UTC)
	got := ftSince(t, Fetcher{Overlap: 2 * time.Second}, mark, ftNow, "America/New_York")
	if want := "07-15-2026 12:00:03.0"; got != want {
		t.Errorf("since = %q, want %q", got, want)
	}
}

func TestFetchSinceFallBackVectors(t *testing.T) {
	cases := []struct {
		name string
		mark time.Time
		now  time.Time
		want string
	}{
		{"mark in last daylight hour", time.Date(2026, 11, 1, 5, 54, 59, 900_000_000, time.UTC), time.Date(2026, 11, 1, 6, 5, 0, 0, time.UTC), "11-01-2026 00:59:59.9"},
		{"usual is earlier", time.Date(2026, 11, 1, 4, 30, 0, 0, time.UTC), time.Date(2026, 11, 1, 6, 5, 0, 0, time.UTC), "11-01-2026 00:29:59.9"},
		{"mark after shift", time.Date(2026, 11, 1, 6, 4, 0, 0, time.UTC), time.Date(2026, 11, 1, 6, 10, 0, 0, time.UTC), "11-01-2026 01:03:59.9"},
		{"now before shift", time.Date(2026, 11, 1, 5, 54, 59, 900_000_000, time.UTC), time.Date(2026, 11, 1, 5, 59, 0, 0, time.UTC), "11-01-2026 01:54:59.8"},
		{"now at shift", time.Date(2026, 11, 1, 5, 54, 59, 900_000_000, time.UTC), time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC), "11-01-2026 00:59:59.9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ftSince(t, Fetcher{}, tc.mark, tc.now, "America/New_York"); got != tc.want {
				t.Errorf("since = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFetchSinceFiltersEvents(t *testing.T) {
	c := maxtimetest.New(t)
	c.Add(
		maxtimetest.Event{ID: 1, Stamp: "07-15-2026 12:00:00.3", Code: 1, Param: 1},
		maxtimetest.Event{ID: 2, Stamp: "07-15-2026 12:00:00.4", Code: 1, Param: 1},
		maxtimetest.Event{ID: 3, Stamp: "07-15-2026 12:00:00.5", Code: 1, Param: 1},
	)
	mark := time.Date(2026, 7, 15, 16, 0, 0, 500_000_000, time.UTC)
	body, err := Fetcher{}.Fetch(t.Context(), ftAssignment(t, ftConfig(c), &mark), ftNow)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	s := string(body)
	if strings.Contains(s, `<Event ID="1"`) || strings.Contains(s, `<Event ID="2"`) || !strings.Contains(s, `<Event ID="3"`) {
		t.Errorf("body = %q, want only event 3", s)
	}
}

func TestFetchBasicAuthSent(t *testing.T) {
	c := maxtimetest.New(t)
	cfg := ftConfig(c)
	cfg["username"] = "YOUR_USER"
	cfg["password"] = "YOUR_PASSWORD"
	if _, err := (Fetcher{}).Fetch(t.Context(), ftAssignment(t, cfg, nil), ftNow); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	r := &http.Request{Header: ftOnlyRequest(t, c).Header}
	user, pass, ok := r.BasicAuth()
	if !ok || user != "YOUR_USER" || pass != "YOUR_PASSWORD" {
		t.Errorf("basic auth = %q, %q, %v; want YOUR_USER, YOUR_PASSWORD, true", user, pass, ok)
	}
}

func TestFetchNoAuthWhenUnset(t *testing.T) {
	c := maxtimetest.New(t)
	if _, err := (Fetcher{}).Fetch(t.Context(), ftAssignment(t, ftConfig(c), nil), ftNow); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got := ftOnlyRequest(t, c).Header.Get("Authorization"); got != "" {
		t.Errorf("Authorization = %q, want none", got)
	}
}

func TestFetchMissingConfigErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(cfg map[string]any)
	}{
		{"no host", func(cfg map[string]any) { delete(cfg, "host") }},
		{"empty host", func(cfg map[string]any) { cfg["host"] = "" }},
		{"host not string", func(cfg map[string]any) { cfg["host"] = float64(1) }},
		{"no port", func(cfg map[string]any) { delete(cfg, "port") }},
		{"port is string", func(cfg map[string]any) { cfg["port"] = "80" }},
		{"no path", func(cfg map[string]any) { delete(cfg, "path") }},
		{"empty path", func(cfg map[string]any) { cfg["path"] = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := maxtimetest.New(t)
			cfg := ftConfig(c)
			tc.mutate(cfg)
			body, err := Fetcher{}.Fetch(t.Context(), ftAssignment(t, cfg, nil), ftNow)
			if !errors.Is(err, ErrMissingConfig) {
				t.Fatalf("err = %v, want ErrMissingConfig", err)
			}
			if len(body) != 0 {
				t.Errorf("body = %q, want none on error", body)
			}
			if n := len(c.Requests()); n != 0 {
				t.Errorf("controller got %d requests, want 0", n)
			}
		})
	}
}

func TestFetchBadTimezoneErrors(t *testing.T) {
	c := maxtimetest.New(t)
	mark := time.Date(2026, 7, 15, 16, 0, 0, 0, time.UTC)
	a := ftAssignment(t, ftConfig(c), &mark)
	a.SourceTimezone = "Not/A_Zone"
	if _, err := (Fetcher{}).Fetch(t.Context(), a, ftNow); err == nil {
		t.Fatal("Fetch with an unknown zone returned no error")
	}
}

func TestFetchNon200StatusErrors(t *testing.T) {
	c := maxtimetest.New(t)
	c.SetStatus(http.StatusServiceUnavailable)
	body, err := Fetcher{}.Fetch(t.Context(), ftAssignment(t, ftConfig(c), nil), ftNow)
	if !errors.Is(err, ErrStatus) {
		t.Fatalf("err = %v, want ErrStatus", err)
	}
	if !strings.Contains(err.Error(), "503") {
		t.Errorf("err = %q, want it to name 503", err.Error())
	}
	if len(body) != 0 {
		t.Errorf("body = %q, want none on error", body)
	}
}

func TestFetchMalformedBodyReturned(t *testing.T) {
	c := maxtimetest.New(t)
	c.SetMalformed(true)
	body, err := Fetcher{}.Fetch(t.Context(), ftAssignment(t, ftConfig(c), nil), ftNow)
	if err != nil {
		t.Fatalf("Fetch: %v (Fetch must not decode)", err)
	}
	if len(body) == 0 {
		t.Error("body is empty, want the raw malformed body")
	}
}

func TestFetchHungHonoursContext(t *testing.T) {
	c := maxtimetest.New(t)
	c.SetHang(true)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := Fetcher{}.Fetch(ctx, ftAssignment(t, ftConfig(c), nil), ftNow)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestFetchUseTLSFalseHTTP(t *testing.T) {
	c := maxtimetest.New(t)
	cfg := ftConfig(c)
	cfg["use_tls"] = false
	if _, err := (Fetcher{}).Fetch(t.Context(), ftAssignment(t, cfg, nil), ftNow); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	ftOnlyRequest(t, c)
}

func TestFetchUseTLSUsesHTTPS(t *testing.T) {
	var sawTLS atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawTLS.Store(r.TLS != nil)
		if _, err := w.Write([]byte("<EventResponses></EventResponses>")); err != nil {
			return
		}
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("Atoi: %v", err)
	}
	cfg := map[string]any{
		"host":    host,
		"port":    float64(port),
		"path":    maxtimetest.FullLogPath,
		"use_tls": true,
	}
	body, err := Fetcher{Client: srv.Client()}.Fetch(t.Context(), ftAssignment(t, cfg, nil), ftNow)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !sawTLS.Load() {
		t.Error("request did not arrive over TLS")
	}
	if string(body) != "<EventResponses></EventResponses>" {
		t.Errorf("body = %q", body)
	}
}
