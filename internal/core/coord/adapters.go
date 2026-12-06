package coord

import (
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/assign"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/marks"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

var (
	_ marks.Owners  = EngineOwners{}
	_ marks.Signals = StoreSignals{}
)

// EngineOwners adapts an assign.Engine to marks.Owners.
type EngineOwners struct {
	Engine *assign.Engine
}

// Holds reports whether the Engine names pollerID as signalID's owner, which
// includes a disconnected poller still inside its grace period.
func (o EngineOwners) Holds(pollerID, signalID string) bool {
	owner, ok := o.Engine.Owner(signalID)
	return ok && owner == pollerID
}

// StoreSignals adapts a signals.Store to marks.Signals.
type StoreSignals struct {
	Store *signals.Store
}

// Exists reports whether the Store holds signalID.
func (s StoreSignals) Exists(signalID string) bool {
	_, err := s.Store.Get(signalID)
	return err == nil
}
