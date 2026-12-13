package signals

import (
	"errors"
	"fmt"
	"sort"
)

// ErrNoControllerType is returned when a signal names no controller type.
var ErrNoControllerType = errors.New("signals: no controller type")

// ErrUnknownControllerType is returned when a controller type does not exist.
var ErrUnknownControllerType = errors.New("signals: unknown controller type")

// ErrInvalidControllerType is returned when a controller type is missing a required field.
var ErrInvalidControllerType = errors.New("signals: invalid controller type")

// ControllerTypeMaxTime is the built-in Q-Free MaxTime controller type.
const ControllerTypeMaxTime = "maxtime"

// ControllerType is a controller type and its collection defaults. Defaults
// is a collection block with the same keys a signal's collection block uses.
// MethodID is the method id of the pollers that collect its signals; a
// signal's own "method_id" overrides it, and a signal with neither is not
// pollable.
type ControllerType struct {
	ID          string
	Description string
	MethodID    string
	Defaults    map[string]any
}

// builtInControllerTypes returns the types every Store starts with.
func builtInControllerTypes() []ControllerType {
	return []ControllerType{{
		ID:          ControllerTypeMaxTime,
		Description: "Q-Free MaxTime",
		Defaults: map[string]any{
			"method":  MethodHTTPPull,
			"port":    defaultHTTPPort,
			"path":    defaultHTTPPath,
			"use_tls": false,
			"format":  "xml",
		},
	}}
}

func (ct ControllerType) clone() ControllerType {
	if ct.Defaults != nil {
		ct.Defaults = cloneJSONObject(ct.Defaults)
	}
	return ct
}

// UpsertControllerType inserts or replaces a controller type and publishes
// ChangeUpdated for every stored signal of that type, in signal id order.
func (s *Store) UpsertControllerType(ct ControllerType) error {
	if ct.ID == "" {
		return fmt.Errorf("%w: empty id", ErrInvalidControllerType)
	}
	stored := ct.clone()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.controllerTypes[ct.ID] = stored
	var ids []string
	for id, sig := range s.signals {
		if sig.ControllerTypeID == ct.ID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		s.publishLocked(ChangeEvent{Kind: ChangeUpdated, SignalID: id})
	}
	return nil
}

// ControllerType returns a copy of the controller type with the given id, or
// an error wrapping ErrUnknownControllerType.
func (s *Store) ControllerType(id string) (ControllerType, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ct, ok := s.controllerTypes[id]
	if !ok {
		return ControllerType{}, fmt.Errorf("controller type %s: %w", id, ErrUnknownControllerType)
	}
	return ct.clone(), nil
}

// EffectiveCollection returns a copy of sig's effective collection block: its
// controller type's Defaults with the signal's own collection keys on top.
// It fails with ErrNoControllerType or ErrUnknownControllerType for a missing
// or unknown type, ErrNoCollection when the signal has no collection block,
// and ErrInvalidCollection when that block is not an object.
func (s *Store) EffectiveCollection(sig Signal) (map[string]any, error) {
	if sig.ControllerTypeID == "" {
		return nil, fmt.Errorf("signal %s: %w", sig.SignalID, ErrNoControllerType)
	}
	ct, err := s.ControllerType(sig.ControllerTypeID)
	if err != nil {
		return nil, fmt.Errorf("signal %s: %w", sig.SignalID, err)
	}
	raw, ok := sig.Metadata["collection"]
	if !ok || raw == nil {
		return nil, fmt.Errorf("signal %s: %w", sig.SignalID, ErrNoCollection)
	}
	block, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("signal %s: collection is %T, not an object: %w", sig.SignalID, raw, ErrInvalidCollection)
	}
	eff := ct.Defaults
	if eff == nil {
		eff = make(map[string]any, len(block))
	}
	for k, v := range block {
		eff[k] = cloneJSONValue(v)
	}
	return eff, nil
}

// CollectionMethod returns the method named in sig's effective collection
// block, so a method that comes only from its controller type is found. When
// the effective block cannot be built (no or unknown type, no block) it falls
// back to the signal's own block. It never fails, so it can name the method of
// a signal that is not pollable; it returns "" when the method is absent or
// not a string.
func (s *Store) CollectionMethod(sig Signal) string {
	block, err := s.EffectiveCollection(sig)
	if err != nil {
		return CollectionMethod(sig)
	}
	method, _ := block["method"].(string)
	return method
}
