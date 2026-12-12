package storage_test

// ASSUMPTIONS:
// - storage.Open(ctx, Config) returns (*storage.DB, error) and (*DB).Close() returns error.
// - Open resolves Port 0 to the engine default before calling Driver.Open, so the default is
//   observable in the Config the driver receives (storagetest.Fake.LastConfig).
// - Open pings the pool after Driver.Open, so a ping error surfaces from Open.
// - The Validate error text names the field in lower case somewhere (for example "empty host").
// - Config.LogValue returns a group with a "password" attr; String and LogValue use value receivers.
// - Bucket is an integer type, so storage.Bucket(99) is out of range.
// - storagetest.Swap with a nil driver leaves the engine unregistered for the test.

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun/dialect"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagetest"
)

const stSecret = "s3cr3t-Zebra-Quokka-9917"

var stEngines = []storage.Engine{storage.Postgres, storage.MSSQL, storage.Oracle, storage.MySQL, storage.MariaDB}

func stConfig(e storage.Engine) storage.Config {
	return storage.Config{
		Engine:   e,
		Host:     "db.example.test",
		User:     "tsigma",
		Database: "tsigma",
	}
}

func stOpen(t *testing.T, cfg storage.Config) *storage.DB {
	t.Helper()
	db, err := storage.Open(t.Context(), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return db
}

func stSwapFake(t *testing.T, e storage.Engine) *storagetest.Fake {
	t.Helper()
	f := storagetest.NewFake()
	f.SetEngine(e)
	storagetest.Swap(t, e, f)
	return f
}

func stExpectPanic(t *testing.T, what string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: expected a panic, got none", what)
		}
	}()
	fn()
}

func TestConfigValidateAcceptsValidConfig(t *testing.T) {
	for _, e := range stEngines {
		t.Run(string(e), func(t *testing.T) {
			cfg := stConfig(e)
			if err := cfg.Validate(); err != nil {
				t.Errorf("Validate minimal config: %v", err)
			}
			cfg.Port = 0
			cfg.Namespace = "events_2"
			cfg.Password = stSecret
			if err := cfg.Validate(); err != nil {
				t.Errorf("Validate with namespace: %v", err)
			}
			cfg.Port = 65535
			if err := cfg.Validate(); err != nil {
				t.Errorf("Validate port 65535: %v", err)
			}
			cfg.Port = 1
			if err := cfg.Validate(); err != nil {
				t.Errorf("Validate port 1: %v", err)
			}
		})
	}
}

func TestConfigValidateRejectsInvalidField(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*storage.Config)
		field  string
	}{
		{"empty engine", func(c *storage.Config) { c.Engine = "" }, "engine"},
		{"unknown engine", func(c *storage.Config) { c.Engine = "sqlite" }, "engine"},
		{"empty host", func(c *storage.Config) { c.Host = "" }, "host"},
		{"empty user", func(c *storage.Config) { c.User = "" }, "user"},
		{"empty database", func(c *storage.Config) { c.Database = "" }, "database"},
		{"negative port", func(c *storage.Config) { c.Port = -1 }, "port"},
		{"port too large", func(c *storage.Config) { c.Port = 65536 }, "port"},
		{"namespace with dash", func(c *storage.Config) { c.Namespace = "bad-name" }, "namespace"},
		{"namespace leading digit", func(c *storage.Config) { c.Namespace = "1abc" }, "namespace"},
		{"namespace with dot", func(c *storage.Config) { c.Namespace = "a.b" }, "namespace"},
		{"namespace with quote", func(c *storage.Config) { c.Namespace = `a"b` }, "namespace"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := stConfig(storage.Postgres)
			cfg.Password = stSecret
			tc.mutate(&cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatal("Validate returned nil, want an error")
			}
			if !errors.Is(err, storage.ErrInvalidConfig) {
				t.Errorf("Validate error %v does not wrap ErrInvalidConfig", err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), tc.field) {
				t.Errorf("Validate error %q does not name field %q", err, tc.field)
			}
			if strings.Contains(err.Error(), stSecret) {
				t.Errorf("Validate error %q contains the password", err)
			}
		})
	}
}

func TestOpenAppliesEngineDefaultPort(t *testing.T) {
	cases := []struct {
		engine storage.Engine
		port   int
	}{
		{storage.Postgres, 5432},
		{storage.MSSQL, 1433},
		{storage.Oracle, 1521},
		{storage.MySQL, 3306},
		{storage.MariaDB, 3306},
	}
	for _, tc := range cases {
		t.Run(string(tc.engine), func(t *testing.T) {
			f := stSwapFake(t, tc.engine)
			cfg := stConfig(tc.engine)
			cfg.Port = 0
			stOpen(t, cfg)
			if got := f.LastConfig().Port; got != tc.port {
				t.Errorf("driver received Port %d, want default %d", got, tc.port)
			}
		})
	}
}

func TestOpenKeepsExplicitPort(t *testing.T) {
	f := stSwapFake(t, storage.Postgres)
	cfg := stConfig(storage.Postgres)
	cfg.Port = 6543
	stOpen(t, cfg)
	if got := f.LastConfig().Port; got != 6543 {
		t.Errorf("driver received Port %d, want 6543", got)
	}
}

func TestConfigStringRedactsPassword(t *testing.T) {
	cfg := stConfig(storage.Postgres)
	cfg.Password = stSecret
	s := cfg.String()
	if strings.Contains(s, stSecret) {
		t.Errorf("String() = %q contains the password", s)
	}
	if !strings.Contains(s, "REDACTED") {
		t.Errorf("String() = %q, want the password shown as REDACTED", s)
	}

	empty := stConfig(storage.Postgres)
	if s := empty.String(); strings.Contains(s, "REDACTED") {
		t.Errorf("String() with no password = %q, want no REDACTED marker", s)
	}
}

func stPasswordAttr(t *testing.T, v slog.Value) (string, bool) {
	t.Helper()
	if v.Kind() != slog.KindGroup {
		t.Fatalf("LogValue kind = %v, want group", v.Kind())
	}
	for _, a := range v.Group() {
		if a.Key == "password" {
			return a.Value.String(), true
		}
	}
	return "", false
}

func TestConfigLogValueRedactsPassword(t *testing.T) {
	cfg := stConfig(storage.Postgres)
	cfg.Password = stSecret
	v := cfg.LogValue()
	for _, a := range v.Group() {
		if strings.Contains(a.Value.String(), stSecret) {
			t.Errorf("LogValue attr %q contains the password", a.Key)
		}
	}
	got, ok := stPasswordAttr(t, v)
	if !ok {
		t.Fatal("LogValue has no password attr")
	}
	if got != "REDACTED" {
		t.Errorf("password attr = %q, want REDACTED", got)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	logger.Info("open", "config", cfg)
	if strings.Contains(buf.String(), stSecret) {
		t.Errorf("logged config %q contains the password", buf.String())
	}

	empty := stConfig(storage.Postgres)
	got, ok = stPasswordAttr(t, empty.LogValue())
	if !ok {
		t.Fatal("LogValue with no password has no password attr")
	}
	if got != "" {
		t.Errorf("password attr with no password = %q, want empty", got)
	}
}

func TestRegisterPanics(t *testing.T) {
	t.Run("empty engine", func(t *testing.T) {
		stExpectPanic(t, `Register("")`, func() { storage.Register("", storagetest.NewFake()) })
	})
	t.Run("unknown engine", func(t *testing.T) {
		stExpectPanic(t, `Register("sqlite")`, func() { storage.Register("sqlite", storagetest.NewFake()) })
	})
	t.Run("nil driver", func(t *testing.T) {
		storagetest.Swap(t, storage.Postgres, nil)
		stExpectPanic(t, "Register(nil)", func() { storage.Register(storage.Postgres, nil) })
	})
	t.Run("second registration", func(t *testing.T) {
		storagetest.Swap(t, storage.MySQL, nil)
		storage.Register(storage.MySQL, storagetest.NewFake())
		stExpectPanic(t, "second Register", func() { storage.Register(storage.MySQL, storagetest.NewFake()) })
	})
}

func TestOpenInvalidConfigReturnsValidateError(t *testing.T) {
	f := stSwapFake(t, storage.Postgres)
	cfg := stConfig(storage.Postgres)
	cfg.Password = stSecret
	cfg.Host = ""
	want := cfg.Validate()
	if want == nil {
		t.Fatal("Validate returned nil for an empty host")
	}
	_, err := storage.Open(t.Context(), cfg)
	if err == nil {
		t.Fatal("Open returned nil error for an invalid config")
	}
	if !errors.Is(err, storage.ErrInvalidConfig) {
		t.Errorf("Open error %v does not wrap ErrInvalidConfig", err)
	}
	if err.Error() != want.Error() {
		t.Errorf("Open error = %q, want the Validate error %q", err, want)
	}
	if strings.Contains(err.Error(), stSecret) {
		t.Errorf("Open error %q contains the password", err)
	}
	if n := f.OpenCalls(); n != 0 {
		t.Errorf("driver Open called %d times for an invalid config, want 0", n)
	}
}

func TestOpenUnregisteredEngine(t *testing.T) {
	storagetest.Swap(t, storage.Oracle, nil)
	cfg := stConfig(storage.Oracle)
	cfg.Password = stSecret
	_, err := storage.Open(t.Context(), cfg)
	if err == nil {
		t.Fatal("Open returned nil error for an unregistered engine")
	}
	if !errors.Is(err, storage.ErrUnsupported) {
		t.Errorf("Open error %v does not wrap ErrUnsupported", err)
	}
	if strings.Contains(err.Error(), stSecret) {
		t.Errorf("Open error %q contains the password", err)
	}
}

func TestOpenDriverErrorsAreWrapped(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name string
		arm  func(*storagetest.Fake)
	}{
		{"open", func(f *storagetest.Fake) { f.FailOpen(boom) }},
		{"ping", func(f *storagetest.Fake) { f.FailPing(boom) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := stSwapFake(t, storage.Postgres)
			tc.arm(f)
			cfg := stConfig(storage.Postgres)
			cfg.Password = stSecret
			_, err := storage.Open(t.Context(), cfg)
			if err == nil {
				t.Fatalf("Open returned nil error with a failing %s", tc.name)
			}
			if !errors.Is(err, boom) {
				t.Errorf("Open error %v does not wrap the driver error", err)
			}
			if strings.Contains(err.Error(), stSecret) {
				t.Errorf("Open error %q contains the password", err)
			}
		})
	}
}

func TestOpenWrapsPoolInBun(t *testing.T) {
	f := stSwapFake(t, storage.Postgres)
	db := stOpen(t, stConfig(storage.Postgres))
	b := db.Bun()
	if b == nil {
		t.Fatal("Bun() returned nil")
	}
	if got := b.Dialect().Name(); got != dialect.PG {
		t.Errorf("Bun dialect = %v, want %v (the driver's BunDialect)", got, dialect.PG)
	}
	if got := db.Dialect(); got != f.Dialect() {
		t.Errorf("Dialect() = %v, want the driver's dialect", got)
	}
	if got := db.Engine(); got != storage.Postgres {
		t.Errorf("Engine() = %q, want %q", got, storage.Postgres)
	}
}

func TestDBEngineComesFromDriver(t *testing.T) {
	f := stSwapFake(t, storage.MSSQL)
	db := stOpen(t, stConfig(storage.MSSQL))
	if got, want := db.Engine(), f.Dialect().Engine(); got != want {
		t.Errorf("Engine() = %q, want the driver's %q", got, want)
	}
	if got := db.Engine(); got != storage.MSSQL {
		t.Errorf("Engine() = %q, want %q", got, storage.MSSQL)
	}
}

func TestOpenDetectsCapabilitiesOnce(t *testing.T) {
	f := stSwapFake(t, storage.Postgres)
	want := storage.Capabilities{TimescaleDB: true, Partitioning: false, NativeCompression: true}
	f.SetCapabilities(want)
	db := stOpen(t, stConfig(storage.Postgres))
	for i := 0; i < 3; i++ {
		if got := db.Capabilities(); got != want {
			t.Errorf("Capabilities() = %+v, want %+v", got, want)
		}
	}
	if n := f.CapabilitiesCalls(); n != 1 {
		t.Errorf("driver Capabilities called %d times, want 1", n)
	}
}

func TestCloseClosesPool(t *testing.T) {
	f := stSwapFake(t, storage.Postgres)
	db, err := storage.Open(t.Context(), stConfig(storage.Postgres))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := db.Bun().PingContext(t.Context()); err == nil {
		t.Error("Ping after Close returned nil, want an error")
	}
	if n := f.OpenConns(); n != 0 {
		t.Errorf("OpenConns after Close = %d, want 0", n)
	}
}

func TestOpenAppliesMaxOpenConns(t *testing.T) {
	stSwapFake(t, storage.Postgres)
	cfg := stConfig(storage.Postgres)
	cfg.MaxOpenConns = 7
	db := stOpen(t, cfg)
	if got := db.Bun().Stats().MaxOpenConnections; got != 7 {
		t.Errorf("MaxOpenConnections = %d, want 7", got)
	}

	cfg.MaxOpenConns = 0
	db = stOpen(t, cfg)
	if got := db.Bun().Stats().MaxOpenConnections; got != 10 {
		t.Errorf("MaxOpenConnections with zero config = %d, want the storage default 10", got)
	}
}

func stIdleAfterThreeConns(t *testing.T, db *storage.DB) int {
	t.Helper()
	ctx := t.Context()
	b := db.Bun()
	c1, err := b.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn 1: %v", err)
	}
	c2, err := b.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn 2: %v", err)
	}
	c3, err := b.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn 3: %v", err)
	}
	if err := c1.Close(); err != nil {
		t.Fatalf("close conn 1: %v", err)
	}
	if err := c2.Close(); err != nil {
		t.Fatalf("close conn 2: %v", err)
	}
	if err := c3.Close(); err != nil {
		t.Fatalf("close conn 3: %v", err)
	}
	return b.Stats().Idle
}

func TestOpenAppliesMaxIdleConns(t *testing.T) {
	stSwapFake(t, storage.Postgres)
	cfg := stConfig(storage.Postgres)
	cfg.MaxIdleConns = 1
	if got := stIdleAfterThreeConns(t, stOpen(t, cfg)); got != 1 {
		t.Errorf("idle connections = %d, want 1", got)
	}

	cfg.MaxIdleConns = 0
	if got := stIdleAfterThreeConns(t, stOpen(t, cfg)); got != 3 {
		t.Errorf("idle connections with zero config = %d, want all 3 kept (idle defaults to the open size, 10)", got)
	}
}

func stLifetimeClosed(t *testing.T, db *storage.DB) int64 {
	t.Helper()
	b := db.Bun()
	c, err := b.Conn(t.Context())
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := c.Close(); err != nil {
		t.Fatalf("close conn: %v", err)
	}
	return b.Stats().MaxLifetimeClosed
}

func TestOpenAppliesConnMaxLifetime(t *testing.T) {
	stSwapFake(t, storage.Postgres)
	cfg := stConfig(storage.Postgres)
	cfg.ConnMaxLifetime = time.Nanosecond
	if got := stLifetimeClosed(t, stOpen(t, cfg)); got < 1 {
		t.Errorf("MaxLifetimeClosed = %d, want at least 1 with a 1ns lifetime", got)
	}

	cfg.ConnMaxLifetime = 0
	if got := stLifetimeClosed(t, stOpen(t, cfg)); got != 0 {
		t.Errorf("MaxLifetimeClosed with zero config = %d, want 0 (default 30m; no connection that old)", got)
	}
}

func TestValidIdentifier(t *testing.T) {
	valid := []string{"a", "A", "_", "_x", "signal_events", "Signal_Events2", strings.Repeat("a", 63)}
	for _, s := range valid {
		if err := storage.ValidIdentifier(s); err != nil {
			t.Errorf("ValidIdentifier(%q) = %v, want nil", s, err)
		}
	}
	invalid := []string{
		"",
		strings.Repeat("a", 64),
		"1abc",
		`"abc"`,
		"a'b",
		"a b",
		" a",
		"a;b",
		"a-b",
		"a.b",
	}
	for _, s := range invalid {
		err := storage.ValidIdentifier(s)
		if err == nil {
			t.Errorf("ValidIdentifier(%q) = nil, want an error", s)
			continue
		}
		if !errors.Is(err, storage.ErrInvalidIdentifier) {
			t.Errorf("ValidIdentifier(%q) error %v does not wrap ErrInvalidIdentifier", s, err)
		}
	}
}

func TestBucketDuration(t *testing.T) {
	cases := []struct {
		name   string
		bucket storage.Bucket
		want   time.Duration
	}{
		{"minute", storage.Minute, time.Minute},
		{"five minutes", storage.FiveMinutes, 5 * time.Minute},
		{"fifteen minutes", storage.FifteenMinutes, 15 * time.Minute},
		{"thirty minutes", storage.ThirtyMinutes, 30 * time.Minute},
		{"hour", storage.Hour, time.Hour},
		{"day", storage.Day, 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.bucket.Duration(); got != tc.want {
				t.Errorf("Duration() = %v, want %v", got, tc.want)
			}
			if !tc.bucket.Valid() {
				t.Error("Valid() = false, want true")
			}
		})
	}
}

func TestBucketOutOfRange(t *testing.T) {
	b := storage.Bucket(99)
	if got := b.Duration(); got != 0 {
		t.Errorf("Duration() of out-of-range bucket = %v, want 0", got)
	}
	if b.Valid() {
		t.Error("Valid() of out-of-range bucket = true, want false")
	}
}
