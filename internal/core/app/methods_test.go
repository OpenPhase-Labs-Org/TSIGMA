package app

// ASSUMPTIONS:
// - The controller type id "maxtime" is used as a literal (signals.ControllerTypeMaxTime =
//   "maxtime"); the unknown-type error is checked with errors.Is against
//   signals.ErrUnknownControllerType.
// - The baseline Defaults of the maxtime type are read from an App built with nil TypeMethods.

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

const methodsTestZone = "America/New_York"

func TestErrEmptyTypeMethodMessage(t *testing.T) {
	want := "app: empty method id for controller type"
	if ErrEmptyTypeMethod == nil {
		t.Fatal("ErrEmptyTypeMethod is nil")
	}
	if got := ErrEmptyTypeMethod.Error(); got != want {
		t.Fatalf("ErrEmptyTypeMethod.Error() = %q, want %q", got, want)
	}
}

func TestNewTypeMethodsSetsMethodID(t *testing.T) {
	a, err := New(Config{
		DefaultTimezone: methodsTestZone,
		TypeMethods:     map[string]string{"maxtime": "mt"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a == nil {
		t.Fatal("New returned a nil App with a nil error")
	}
	ct, err := a.Store().ControllerType("maxtime")
	if err != nil {
		t.Fatalf("ControllerType(maxtime): %v", err)
	}
	if ct.MethodID != "mt" {
		t.Fatalf("MethodID = %q, want %q", ct.MethodID, "mt")
	}
	if ct.ID != "maxtime" {
		t.Fatalf("ID = %q, want %q", ct.ID, "maxtime")
	}
}

func TestNewTypeMethodsKeepsDefaults(t *testing.T) {
	base, err := New(Config{DefaultTimezone: methodsTestZone})
	if err != nil {
		t.Fatalf("New (baseline): %v", err)
	}
	if base == nil {
		t.Fatal("New (baseline) returned a nil App with a nil error")
	}
	want, err := base.Store().ControllerType("maxtime")
	if err != nil {
		t.Fatalf("ControllerType(maxtime) baseline: %v", err)
	}

	a, err := New(Config{
		DefaultTimezone: methodsTestZone,
		TypeMethods:     map[string]string{"maxtime": "mt"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a == nil {
		t.Fatal("New returned a nil App with a nil error")
	}
	got, err := a.Store().ControllerType("maxtime")
	if err != nil {
		t.Fatalf("ControllerType(maxtime): %v", err)
	}
	if !reflect.DeepEqual(got.Defaults, want.Defaults) {
		t.Fatalf("Defaults = %#v, want %#v", got.Defaults, want.Defaults)
	}
	if got.Description != want.Description {
		t.Fatalf("Description = %q, want %q", got.Description, want.Description)
	}
}

func TestNewNilTypeMethodsLeavesMethodIDEmpty(t *testing.T) {
	a, err := New(Config{DefaultTimezone: methodsTestZone})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a == nil {
		t.Fatal("New returned a nil App with a nil error")
	}
	ct, err := a.Store().ControllerType("maxtime")
	if err != nil {
		t.Fatalf("ControllerType(maxtime): %v", err)
	}
	if ct.MethodID != "" {
		t.Fatalf("MethodID = %q, want empty", ct.MethodID)
	}
}

func TestNewUnknownControllerTypeErrors(t *testing.T) {
	a, err := New(Config{
		DefaultTimezone: methodsTestZone,
		TypeMethods:     map[string]string{"nosuchtype": "mt"},
	})
	if err == nil {
		t.Fatal("New returned nil error for an unknown controller type")
	}
	if a != nil {
		t.Fatal("New returned a non-nil App with an error")
	}
	if errors.Is(err, ErrEmptyTypeMethod) {
		t.Fatalf("error %v wraps ErrEmptyTypeMethod, want the unknown-type error", err)
	}
	if !errors.Is(err, signals.ErrUnknownControllerType) {
		t.Fatalf("error %v does not wrap signals.ErrUnknownControllerType", err)
	}
	if !strings.Contains(err.Error(), "nosuchtype") {
		t.Fatalf("error %q does not name the unknown controller type", err.Error())
	}
}

func TestNewEmptyTypeMethodErrors(t *testing.T) {
	a, err := New(Config{
		DefaultTimezone: methodsTestZone,
		TypeMethods:     map[string]string{"maxtime": ""},
	})
	if err == nil {
		t.Fatal("New returned nil error for an empty method id")
	}
	if a != nil {
		t.Fatal("New returned a non-nil App with an error")
	}
	if !errors.Is(err, ErrEmptyTypeMethod) {
		t.Fatalf("error %v does not wrap ErrEmptyTypeMethod", err)
	}
}

func TestNewEmptyTypeMethodForUnknownTypeErrors(t *testing.T) {
	a, err := New(Config{
		DefaultTimezone: methodsTestZone,
		TypeMethods:     map[string]string{"nosuchtype": ""},
	})
	if err == nil {
		t.Fatal("New returned nil error for an empty method id on an unknown type")
	}
	if a != nil {
		t.Fatal("New returned a non-nil App with an error")
	}
	if !errors.Is(err, ErrEmptyTypeMethod) {
		t.Fatalf("error %v does not wrap ErrEmptyTypeMethod", err)
	}
}
