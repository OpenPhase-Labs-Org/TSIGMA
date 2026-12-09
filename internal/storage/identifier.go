package storage

import (
	"fmt"
	"regexp"
)

// maxIdentifierLen is the longest identifier accepted, in bytes. It is
// PostgreSQL's limit, the smallest of the supported engines'.
const maxIdentifierLen = 63

var identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidIdentifier reports whether s is a safe SQL identifier: a letter or
// underscore, then letters, digits or underscores, at most 63 bytes. The
// error wraps ErrInvalidIdentifier.
func ValidIdentifier(s string) error {
	if s == "" {
		return fmt.Errorf("%w: empty", ErrInvalidIdentifier)
	}
	if len(s) > maxIdentifierLen {
		return fmt.Errorf("%w: %d bytes, longer than %d", ErrInvalidIdentifier, len(s), maxIdentifierLen)
	}
	if !identifierRE.MatchString(s) {
		return fmt.Errorf("%w: %q", ErrInvalidIdentifier, s)
	}
	return nil
}
