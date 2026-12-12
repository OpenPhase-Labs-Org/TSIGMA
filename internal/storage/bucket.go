package storage

import "time"

// Bucket is a time-bucket width. Buckets are aligned to the Unix epoch in
// UTC on every engine.
type Bucket int

// Bucket widths.
const (
	Minute Bucket = iota + 1
	FiveMinutes
	FifteenMinutes
	ThirtyMinutes
	Hour
	Day
)

var bucketDurations = map[Bucket]time.Duration{
	Minute:         time.Minute,
	FiveMinutes:    5 * time.Minute,
	FifteenMinutes: 15 * time.Minute,
	ThirtyMinutes:  30 * time.Minute,
	Hour:           time.Hour,
	Day:            24 * time.Hour,
}

// Duration returns the bucket width, or 0 for an unknown bucket.
func (b Bucket) Duration() time.Duration { return bucketDurations[b] }

// Valid reports whether b is a known bucket.
func (b Bucket) Valid() bool {
	_, ok := bucketDurations[b]
	return ok
}
