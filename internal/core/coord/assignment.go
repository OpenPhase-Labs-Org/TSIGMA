package coord

import (
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	methodv1 "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

// controllerAssignments builds the Endpoint for each signal id.
// A signal that has gone from the Store, or no longer parses, is skipped:
// the Store change that caused it reaches the Pools through Start.
func (s *Server) controllerAssignments(ids []string) []*methodv1.Endpoint {
	out := make([]*methodv1.Endpoint, 0, len(ids))
	for _, id := range ids {
		ca, err := s.controllerAssignment(id)
		if err != nil {
			slog.Warn("coord: signal left out of assignment", "signal_id", id, "error", err)
			continue
		}
		out = append(out, ca)
	}
	return out
}

// controllerAssignment builds one signal's assignment from the Store and
// the stored mark. Config is the signal's effective collection block (its
// controller type's defaults under its own keys) with "host" set
// from its IP address and "timeout_seconds" set to the parsed value, or the
// installation default when the block has none; it carries credentials, so
// it goes only to the poller that holds the signal. PollTimeout carries the
// same timeout, which is the deadline the poller gives each collect.
func (s *Server) controllerAssignment(id string) (*methodv1.Endpoint, error) {
	sig, err := s.store.Get(id)
	if err != nil {
		return nil, err
	}
	cfg, err := s.store.ParseCollection(sig)
	if err != nil {
		return nil, err
	}
	block, err := s.store.EffectiveCollection(sig)
	if err != nil {
		return nil, err
	}
	block["host"] = cfg.Host
	block["timeout_seconds"] = cfg.TimeoutSeconds
	config, err := structpb.NewStruct(block)
	if err != nil {
		return nil, fmt.Errorf("signal %s: collection block: %w: %w", id, signals.ErrInvalidCollection, err)
	}
	ca := &methodv1.Endpoint{
		DeviceId:       id,
		Config:         config,
		DeviceType:     methodv1.DeviceType_DEVICE_TYPE_CONTROLLER,
		SourceTimezone: cfg.SourceTimezone,
		PollInterval:   durationpb.New(cfg.PollInterval),
		PollTimeout:    durationpb.New(time.Duration(cfg.TimeoutSeconds) * time.Second),
	}
	if mark, ok := s.marks.Mark(id, cfg.Method); ok {
		ca.HighWaterMark = highWaterMarkProto(mark)
	}
	return ca, nil
}

// highWaterMarkProto converts a stored mark to its wire form; absent times
// and sequence stay absent.
func highWaterMarkProto(m signals.HighWaterMark) *methodv1.HighWaterMark {
	return &methodv1.HighWaterMark{
		LastFilename:       m.LastFilename,
		LastFileMtime:      timestampProto(m.LastFileMtime),
		FilesHash:          m.FilesHash,
		LastEventTimestamp: timestampProto(m.LastEventTimestamp),
		LastSuccessfulPoll: timestampProto(m.LastSuccessfulPoll),
		LastEventSequence:  m.LastEventSequence,
	}
}

func timestampProto(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

// highWaterMarkFromProto converts a reported mark to its stored form; absent
// times and sequence stay absent and a nil mark is the zero mark.
func highWaterMarkFromProto(m *methodv1.HighWaterMark) signals.HighWaterMark {
	hwm := signals.HighWaterMark{
		LastFilename:       m.GetLastFilename(),
		LastFileMtime:      timeFromProto(m.GetLastFileMtime()),
		FilesHash:          m.GetFilesHash(),
		LastEventTimestamp: timeFromProto(m.GetLastEventTimestamp()),
		LastSuccessfulPoll: timeFromProto(m.GetLastSuccessfulPoll()),
	}
	if m != nil {
		// The checkpoint store copies the pointer on Put.
		hwm.LastEventSequence = m.LastEventSequence
	}
	return hwm
}

func timeFromProto(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil {
		return nil
	}
	t := ts.AsTime()
	return &t
}

// markRejected builds the MarkRejected response for signalID, carrying err
// as the reason.
func markRejected(signalID string, err error) *methodv1.ConnectResponse {
	return &methodv1.ConnectResponse{Payload: &methodv1.ConnectResponse_MarkRejected{
		MarkRejected: &methodv1.MarkRejected{DeviceId: signalID, Reason: err.Error()},
	}}
}
