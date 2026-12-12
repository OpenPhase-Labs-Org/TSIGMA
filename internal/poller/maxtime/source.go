package maxtime

import (
	"time"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus"
	"github.com/OpenPhase-Labs-Org/tsigma-sdk/poller"
)

// Provenance is the header provenance of every message a MaxTime poller
// publishes.
var Provenance = bus.Provenance{Method: bus.MethodHTTPPull, Decoder: "maxtime"}

var _ poller.Source = Source{}

// Source is the MaxTime poller.Source: its Fetcher reads a controller's
// event log and Decode turns the log into events. The SDK's
// poller.Publisher runs it and publishes what it decodes.
type Source struct {
	Fetcher
}

// Decode decodes body in the endpoint's log format (its collection key
// format) and source time zone.
func (s Source) Decode(body []byte, ep *methodv1.Endpoint, now time.Time) ([]bus.Event, []poller.Failure, error) {
	format, loc, err := logFormat(ep)
	if err != nil {
		return nil, nil, err
	}
	return Decode(body, format, loc, now)
}
