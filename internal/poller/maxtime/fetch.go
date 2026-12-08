package maxtime

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	coordv1 "github.com/OpenPhase-Labs-Org/tsigma/gen/tsigma/coord/v1"
)

// ErrStatus reports a non-success HTTP status from the controller.
var ErrStatus = errors.New("maxtime: unexpected status")

// ErrMissingConfig reports a collection block missing a required key, or
// holding it with the wrong type.
var ErrMissingConfig = errors.New("maxtime: missing config")

// DefaultOverlap is how far before the mark a poll's since reaches.
const DefaultOverlap = 100 * time.Millisecond

// repeatLead is how far before the start of a repeated fall-back hour the
// first poll after the shift reaches back.
const repeatLead = 100 * time.Millisecond

// Collection keys read by Fetch.
const (
	keyHost     = "host"
	keyPort     = "port"
	keyPath     = "path"
	keyUseTLS   = "use_tls"
	keyFormat   = "format"
	keyUsername = "username"
	keyPassword = "password"
)

// Fetcher pulls a MaxTime controller's event log over HTTP. A nil Client
// means http.DefaultClient; a zero Overlap means DefaultOverlap.
type Fetcher struct {
	Client  *http.Client
	Overlap time.Duration
}

// Fetch requests the controller's event log for assignment a and returns
// the decompressed body. It does not decode it. With no high-water mark it
// asks for the full log; with one it asks for events since the mark minus
// the overlap, reaching back to just before a repeated fall-back hour when
// a fall-back shift lies after the mark and at or before now.
func (f Fetcher) Fetch(ctx context.Context, a *coordv1.ControllerAssignment, now time.Time) ([]byte, error) {
	cfg := a.GetConfig().AsMap()
	reqURL, err := f.buildURL(cfg, a, now)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("maxtime: build request: %w", err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	user, _ := cfg[keyUsername].(string)
	pass, _ := cfg[keyPassword].(string)
	if user != "" || pass != "" {
		req.SetBasicAuth(user, pass)
	}

	client := f.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("maxtime: request: %w", err)
	}
	defer func() {
		if cerr := resp.Body.Close(); cerr != nil {
			slog.Warn("maxtime: close response body", "err", cerr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %d %s", ErrStatus, resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	var r io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("maxtime: gzip: %w", err)
		}
		defer func() {
			if cerr := gz.Close(); cerr != nil {
				slog.Warn("maxtime: close gzip reader", "err", cerr)
			}
		}()
		r = gz
	}
	body, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("maxtime: read body: %w", err)
	}
	return body, nil
}

// buildURL builds the request URL from the collection config cfg and a's
// zone and mark.
func (f Fetcher) buildURL(cfg map[string]any, a *coordv1.ControllerAssignment, now time.Time) (string, error) {
	host, ok := cfg[keyHost].(string)
	if !ok || host == "" {
		return "", fmt.Errorf("%w: %s", ErrMissingConfig, keyHost)
	}
	port, ok := cfg[keyPort].(float64)
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrMissingConfig, keyPort)
	}
	path, ok := cfg[keyPath].(string)
	if !ok || path == "" {
		return "", fmt.Errorf("%w: %s", ErrMissingConfig, keyPath)
	}

	format, loc, err := logFormat(a)
	if err != nil {
		return "", err
	}
	q := url.Values{}
	if format == FormatJSON {
		q.Set("type", "json")
	}
	if mark := a.GetHighWaterMark().GetLastEventTimestamp(); mark != nil {
		q.Set("since", f.since(mark.AsTime(), now, loc).In(loc).Format(stampLayout))
	}

	scheme := "http"
	if useTLS, _ := cfg[keyUseTLS].(bool); useTLS {
		scheme = "https"
	}
	u := url.URL{
		Scheme:   scheme,
		Host:     net.JoinHostPort(host, strconv.FormatInt(int64(port), 10)),
		Path:     path,
		RawQuery: q.Encode(),
	}
	return u.String(), nil
}

// logFormat resolves the log format and zone for assignment a: the
// collection key format (missing means FormatXML; anything other than
// FormatXML or FormatJSON is ErrUnknownFormat) and the source timezone.
// Fetch and Collect both use it, so they agree on both.
func logFormat(a *coordv1.ControllerAssignment) (string, *time.Location, error) {
	format, _ := a.GetConfig().AsMap()[keyFormat].(string)
	switch format {
	case "":
		format = FormatXML
	case FormatXML, FormatJSON:
	default:
		return "", nil, fmt.Errorf("%w: %q", ErrUnknownFormat, format)
	}
	loc, err := time.LoadLocation(a.GetSourceTimezone())
	if err != nil {
		return "", nil, fmt.Errorf("maxtime: source timezone %q: %w", a.GetSourceTimezone(), err)
	}
	return format, loc, nil
}

// since returns the instant a poll reaches back to: mark minus the overlap,
// or, when a fall-back shift lies after mark and at or before now, the
// earlier of that and repeatLead before the start of the repeated hour.
func (f Fetcher) since(mark, now time.Time, loc *time.Location) time.Time {
	overlap := f.Overlap
	if overlap == 0 {
		overlap = DefaultOverlap
	}
	out := mark.Add(-overlap)
	shift, ok := fallBackAfter(loc, mark, now)
	if !ok {
		return out
	}
	// The repeated hour starts at the first reading of the wall clock the
	// shift returns to: the shift minus the size of the drop.
	drop := time.Duration(offsetAt(shift.Add(-time.Nanosecond), loc)-offsetAt(shift, loc)) * time.Second
	if alt := shift.Add(-drop).Add(-repeatLead); alt.Before(out) {
		return alt
	}
	return out
}
