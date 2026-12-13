package main

import (
	"errors"
	"fmt"
	"strings"

	coreapp "github.com/OpenPhase-Labs-Org/tsigma/internal/core/app"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/coord"
)

// errBadPair is returned for a flag value not of the form <key>=<value>.
var errBadPair = errors.New("want <key>=<value>")

// errDuplicateKey is returned when a repeatable pair flag names the same key
// twice.
var errDuplicateKey = errors.New("key given twice")

// pairFlag collects repeated <key>=<value> flags into a key -> value map.
type pairFlag map[string]string

// String reports only the count, never a key or value: values may be tokens.
func (p pairFlag) String() string {
	return fmt.Sprintf("%d value(s)", len(p))
}

// Set adds one <key>=<value> pair, splitting on the first '='.
func (p pairFlag) Set(v string) error {
	key, value, ok := strings.Cut(v, "=")
	if !ok || key == "" || value == "" {
		return errBadPair
	}
	if _, dup := p[key]; dup {
		return errDuplicateKey
	}
	p[key] = value
	return nil
}

// buildConfig fills the poller identity fields of the core config: tokens is
// token -> poller instance id, pollerMethods is instance id -> method id and
// typeMethods is controller type id -> method id. It returns
// coord.CheckPollerMethods's error when an instance has no method id.
func buildConfig(tokens, pollerMethods, typeMethods map[string]string) (coreapp.Config, error) {
	if err := coord.CheckPollerMethods(tokens, pollerMethods); err != nil {
		return coreapp.Config{}, err
	}
	return coreapp.Config{
		Tokens:        tokens,
		PollerMethods: pollerMethods,
		TypeMethods:   typeMethods,
	}, nil
}
