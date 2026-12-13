package coord

import (
	"fmt"
	"sort"
	"strings"
)

// Identities resolves a stream credential to a poller id (decision 7).
// Implementations must never log the token.
type Identities interface {
	// PollerID returns the poller id for token; ok is false when the token
	// is unknown.
	PollerID(token string) (id string, ok bool)
}

// tokenIdentities is an in-memory token -> poller id map.
type tokenIdentities map[string]string

// NewTokenIdentities returns Identities backed by a copy of tokens, a
// token -> poller id map. An empty token never resolves.
func NewTokenIdentities(tokens map[string]string) Identities {
	out := make(tokenIdentities, len(tokens))
	for tok, id := range tokens {
		if tok != "" && id != "" {
			out[tok] = id
		}
	}
	return out
}

// PollerID implements Identities.
func (t tokenIdentities) PollerID(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	id, ok := t[token]
	return id, ok
}

// copyPollerMethods returns a copy of methods (poller instance id -> method
// id) without the entries whose instance id or method id is empty.
func copyPollerMethods(methods map[string]string) map[string]string {
	out := make(map[string]string, len(methods))
	for id, methodID := range methods {
		if id != "" && methodID != "" {
			out[id] = methodID
		}
	}
	return out
}

// CheckPollerMethods reports, as an error wrapping ErrNoMethod, every poller
// instance id in tokens (a token -> instance id map) that methods (instance
// id -> method id) does not bind to a non-empty method id, each named once
// and sorted. It returns nil when every instance is bound or tokens is empty.
func CheckPollerMethods(tokens, methods map[string]string) error {
	unbound := map[string]bool{}
	for _, id := range tokens {
		if id != "" && methods[id] == "" {
			unbound[id] = true
		}
	}
	if len(unbound) == 0 {
		return nil
	}
	ids := make([]string, 0, len(unbound))
	for id := range unbound {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return fmt.Errorf("coord: pollers without a method id: %s: %w", strings.Join(ids, ", "), ErrNoMethod)
}
