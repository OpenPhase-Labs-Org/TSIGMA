package coord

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
