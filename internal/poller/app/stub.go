package app

import (
	"context"
	"log/slog"

	coordv1 "github.com/OpenPhase-Labs-Org/tsigma/gen/tsigma/coord/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// StubCollector stands in for real collection in this slice: it contacts
// no controller and reports a mark whose last event timestamp is now.
type StubCollector struct {
	// Clock is the time source; nil means clock.Real().
	Clock clock.Clock
}

// Collect reports a mark for a without polling the controller.
func (s StubCollector) Collect(_ context.Context, a *coordv1.ControllerAssignment) (*coordv1.HighWaterMark, error) {
	clk := s.Clock
	if clk == nil {
		clk = clock.Real()
	}
	slog.Debug("stub collector: collect", "signal_id", a.GetSignalId(), "method", a.GetMethod())
	return &coordv1.HighWaterMark{LastEventTimestamp: timestamppb.New(clk.Now())}, nil
}
