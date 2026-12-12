package storage_test

// ASSUMPTIONS:
// - stSwapFake(t, e) installs a storagetest fake driver for engine e; its return value (if any) is not needed here.
// - stIdleAfterThreeConns(t, db) int opens 3 conns via db.Bun().Conn, closes each (error checked) and returns Stats().Idle.
// - The fake driver yields a *sql.DB on which Conn(ctx) succeeds without a real server, as the existing pool tests rely on.
// - slog.JSONHandler encodes the message under "msg", the level under "level" ("INFO"), and ints as JSON numbers (float64 after decoding).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

const (
	poolDefaultOpenMsg = "storage: max_open_conns not set; using default"
	poolDefaultIdleMsg = "storage: max_idle_conns not set; using default"
)

func poolDefaultConfig(maxOpen, maxIdle int) storage.Config {
	return storage.Config{
		Engine:       storage.Postgres,
		Host:         "db.example.test",
		User:         "tsigma",
		Database:     "tsigma",
		MaxOpenConns: maxOpen,
		MaxIdleConns: maxIdle,
	}
}

func poolDefaultOpen(t *testing.T, cfg storage.Config) *storage.DB {
	t.Helper()
	stSwapFake(t, cfg.Engine)
	db, err := storage.Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})
	return db
}

func poolDefaultCaptureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func poolDefaultRecords(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	var recs []map[string]any
	for {
		var rec map[string]any
		err := dec.Decode(&rec)
		if errors.Is(err, io.EOF) {
			return recs
		}
		if err != nil {
			t.Fatalf("decode log record: %v (log: %q)", err, buf.String())
		}
		recs = append(recs, rec)
	}
}

func poolDefaultWithMsg(recs []map[string]any, msg string) []map[string]any {
	var out []map[string]any
	for _, r := range recs {
		if m, ok := r["msg"].(string); ok && m == msg {
			out = append(out, r)
		}
	}
	return out
}

func poolDefaultIdleAfter(t *testing.T, db *storage.DB, n int) int {
	t.Helper()
	ctx := context.Background()
	conns := make([]interface{ Close() error }, 0, n)
	for i := 0; i < n; i++ {
		c, err := db.Bun().Conn(ctx)
		if err != nil {
			t.Fatalf("Conn %d: %v", i, err)
		}
		conns = append(conns, c)
	}
	for i, c := range conns {
		if err := c.Close(); err != nil {
			t.Fatalf("Close conn %d: %v", i, err)
		}
	}
	return db.Bun().Stats().Idle
}

func poolDefaultCheckRecord(t *testing.T, rec map[string]any, key string, want int) {
	t.Helper()
	if lvl, ok := rec["level"].(string); !ok || lvl != "INFO" {
		t.Errorf("level = %v, want INFO", rec["level"])
	}
	if eng, ok := rec["engine"].(string); !ok || eng != "postgres" {
		t.Errorf("engine = %v, want %q", rec["engine"], "postgres")
	}
	got, ok := rec[key].(float64)
	if !ok {
		t.Fatalf("%s missing or not a number in %v", key, rec)
	}
	if int(got) != want {
		t.Errorf("%s = %v, want %d", key, got, want)
	}
}

func TestOpenDefaultsMaxOpenConnsToTen(t *testing.T) {
	db := poolDefaultOpen(t, poolDefaultConfig(0, 0))
	if got := db.Bun().Stats().MaxOpenConnections; got != 10 {
		t.Fatalf("MaxOpenConnections = %d, want 10", got)
	}
}

func TestOpenKeepsExplicitMaxOpenConns(t *testing.T) {
	db := poolDefaultOpen(t, poolDefaultConfig(7, 0))
	if got := db.Bun().Stats().MaxOpenConnections; got != 7 {
		t.Fatalf("MaxOpenConnections = %d, want 7", got)
	}
}

func TestOpenDefaultsMaxIdleToDefaultOpenSize(t *testing.T) {
	db := poolDefaultOpen(t, poolDefaultConfig(0, 0))
	if got := stIdleAfterThreeConns(t, db); got != 3 {
		t.Fatalf("idle after three conns = %d, want 3", got)
	}
}

func TestOpenDefaultsMaxIdleToEffectiveExplicitOpenSize(t *testing.T) {
	db := poolDefaultOpen(t, poolDefaultConfig(4, 0))
	if got := db.Bun().Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("MaxOpenConnections = %d, want 4", got)
	}
	if got := poolDefaultIdleAfter(t, db, 4); got != 4 {
		t.Fatalf("idle after four conns = %d, want 4", got)
	}
}

func TestOpenKeepsExplicitMaxIdleConns(t *testing.T) {
	db := poolDefaultOpen(t, poolDefaultConfig(0, 1))
	if got := stIdleAfterThreeConns(t, db); got != 1 {
		t.Fatalf("idle after three conns = %d, want 1", got)
	}
}

func TestOpenLogsBothDefaultsWhenPoolUnset(t *testing.T) {
	buf := poolDefaultCaptureLogs(t)
	poolDefaultOpen(t, poolDefaultConfig(0, 0))
	recs := poolDefaultRecords(t, buf)

	open := poolDefaultWithMsg(recs, poolDefaultOpenMsg)
	if len(open) != 1 {
		t.Fatalf("got %d %q records, want 1 (log: %q)", len(open), poolDefaultOpenMsg, buf.String())
	}
	poolDefaultCheckRecord(t, open[0], "max_open_conns", 10)

	idle := poolDefaultWithMsg(recs, poolDefaultIdleMsg)
	if len(idle) != 1 {
		t.Fatalf("got %d %q records, want 1 (log: %q)", len(idle), poolDefaultIdleMsg, buf.String())
	}
	poolDefaultCheckRecord(t, idle[0], "max_idle_conns", 10)
}

func TestOpenLogsOnlyIdleDefaultWhenOpenSet(t *testing.T) {
	buf := poolDefaultCaptureLogs(t)
	poolDefaultOpen(t, poolDefaultConfig(4, 0))
	recs := poolDefaultRecords(t, buf)

	if open := poolDefaultWithMsg(recs, poolDefaultOpenMsg); len(open) != 0 {
		t.Fatalf("got %d %q records, want 0 (log: %q)", len(open), poolDefaultOpenMsg, buf.String())
	}
	idle := poolDefaultWithMsg(recs, poolDefaultIdleMsg)
	if len(idle) != 1 {
		t.Fatalf("got %d %q records, want 1 (log: %q)", len(idle), poolDefaultIdleMsg, buf.String())
	}
	poolDefaultCheckRecord(t, idle[0], "max_idle_conns", 4)
}

func TestOpenLogsOnlyOpenDefaultWhenIdleSet(t *testing.T) {
	buf := poolDefaultCaptureLogs(t)
	poolDefaultOpen(t, poolDefaultConfig(0, 2))
	recs := poolDefaultRecords(t, buf)

	open := poolDefaultWithMsg(recs, poolDefaultOpenMsg)
	if len(open) != 1 {
		t.Fatalf("got %d %q records, want 1 (log: %q)", len(open), poolDefaultOpenMsg, buf.String())
	}
	poolDefaultCheckRecord(t, open[0], "max_open_conns", 10)
	if idle := poolDefaultWithMsg(recs, poolDefaultIdleMsg); len(idle) != 0 {
		t.Fatalf("got %d %q records, want 0 (log: %q)", len(idle), poolDefaultIdleMsg, buf.String())
	}
}

func TestOpenLogsNothingWhenPoolSetExplicitly(t *testing.T) {
	buf := poolDefaultCaptureLogs(t)
	cfg := poolDefaultConfig(7, 3)
	cfg.ConnMaxLifetime = time.Hour
	poolDefaultOpen(t, cfg)
	if buf.Len() != 0 {
		t.Fatalf("Open logged %q, want nothing", buf.String())
	}
}
