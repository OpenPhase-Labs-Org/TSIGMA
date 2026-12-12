package storage_test

// ASSUMPTIONS:
// - poolDefaultCheckRecord(t, rec, key, want) checks level "INFO", engine "postgres" and
//   int(rec[key].(float64)) == want, as stated in the grounding brief.
// - time.Duration is encoded by slog.JSONHandler as integer nanoseconds (30m -> 1800000000000).

import (
	"testing"
	"time"
)

const poolLifetimeMsg = "storage: conn_max_lifetime not set; using default"

// TestOpenLogsLifetimeDefaultWhenUnset: an unset ConnMaxLifetime defaults to 30 minutes and
// Open logs exactly one Info record saying so.
func TestOpenLogsLifetimeDefaultWhenUnset(t *testing.T) {
	buf := poolDefaultCaptureLogs(t)
	cfg := poolDefaultConfig(10, 10)
	if cfg.ConnMaxLifetime != 0 {
		t.Fatalf("precondition: ConnMaxLifetime = %v, want 0 (unset)", cfg.ConnMaxLifetime)
	}

	poolDefaultOpen(t, cfg)

	recs := poolDefaultWithMsg(poolDefaultRecords(t, buf), poolLifetimeMsg)
	if len(recs) != 1 {
		t.Fatalf("got %d %q records, want exactly 1", len(recs), poolLifetimeMsg)
	}
	poolDefaultCheckRecord(t, recs[0], "conn_max_lifetime", int(30*time.Minute))
}

// TestOpenLogsNoLifetimeDefaultWhenSet: any explicit non-zero ConnMaxLifetime (including a
// negative one) is left as given and logs no conn_max_lifetime default record.
func TestOpenLogsNoLifetimeDefaultWhenSet(t *testing.T) {
	cases := []struct {
		name     string
		lifetime time.Duration
	}{
		{name: "one hour", lifetime: time.Hour},
		{name: "negative one nanosecond", lifetime: -1 * time.Nanosecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := poolDefaultCaptureLogs(t)
			cfg := poolDefaultConfig(10, 10)
			cfg.ConnMaxLifetime = tc.lifetime

			poolDefaultOpen(t, cfg)

			recs := poolDefaultWithMsg(poolDefaultRecords(t, buf), poolLifetimeMsg)
			if len(recs) != 0 {
				t.Fatalf("got %d %q records for explicit lifetime %v, want 0", len(recs), poolLifetimeMsg, tc.lifetime)
			}
		})
	}
}
