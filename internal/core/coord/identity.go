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

// copyPollerTypes returns a copy of types (poller id -> controller type id)
// without the entries whose poller id or type id is empty.
func copyPollerTypes(types map[string]string) map[string]string {
	out := make(map[string]string, len(types))
	for id, typeID := range types {
		if id != "" && typeID != "" {
			out[id] = typeID
		}
	}
	return out
}

// CheckPollerTypes reports, as an error wrapping ErrUntypedPoller, every
// poller id in tokens (a token -> poller id map) that pollerTypes does not
// bind to a non-empty controller type id, each named once and sorted. It
// returns nil when every poller is typed or tokens is empty.
func CheckPollerTypes(tokens, pollerTypes map[string]string) error {
	untyped := map[string]bool{}
	for _, id := range tokens {
		if id != "" && pollerTypes[id] == "" {
			untyped[id] = true
		}
	}
	if len(untyped) == 0 {
		return nil
	}
	ids := make([]string, 0, len(untyped))
	for id := range untyped {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return fmt.Errorf("coord: pollers without a controller type: %s: %w", strings.Join(ids, ", "), ErrUntypedPoller)
}
