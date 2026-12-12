package postgres_test

// ASSUMPTIONS:
// - The postgres package registers storage.Postgres in init, so a blank import
//   is enough for storage.Open to find it.
// - The postgres engine's Bun dialect is *pgdialect.Dialect, as returned by
//   pgdialect.New().
// - pgtest.Server.Config returns a Config storage.Open accepts as is.
// - After Stop, opening or pinging the stopped server fails.

import (
	"context"
	"os"
	"testing"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
	_ "github.com/OpenPhase-Labs-Org/tsigma/internal/storage/postgres"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/postgres/pgtest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagetest"
)

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}

// pgCreateBaseTimeTable creates the TimeRow-shaped table with the given
// primary key columns and DDL suffix (empty, or a PARTITION BY clause). It is
// the one place the time table's columns are written.
func pgCreateBaseTimeTable(t testing.TB, db *storage.DB, table string, pkCols []string, suffix string) {
	t.Helper()
	pk := make([]any, len(pkCols))
	for i, c := range pkCols {
		pk[i] = bun.Ident(c)
	}
	_, err := db.Bun().ExecContext(context.Background(),
		"CREATE TABLE ? (id bigint NOT NULL, ts timestamptz NOT NULL, "+
			"signal_id varchar(64) NOT NULL, val bigint NOT NULL, PRIMARY KEY (?)) "+suffix,
		bun.Ident(table), bun.List(pk))
	if err != nil {
		t.Fatalf("create %s: %v", table, err)
	}
}

// pgCreateTimeTable is the PostgreSQL CreateTimeTable hook. A partitioned
// table is a hypertable with 1-day chunks on TimescaleDB; on plain
// PostgreSQL it is range-partitioned on ts with a default partition so any
// row lands.
func pgCreateTimeTable(t testing.TB, db *storage.DB, table string, partitioned bool) {
	t.Helper()
	ctx := context.Background()
	if !partitioned {
		pgCreateBaseTimeTable(t, db, table, []string{"id"}, "")
		return
	}
	if db.Capabilities().TimescaleDB {
		pgCreateBaseTimeTable(t, db, table, []string{"id", "ts"}, "")
		_, err := db.Bun().ExecContext(ctx,
			"SELECT create_hypertable(?, by_range(?, INTERVAL '1 day'))", table, "ts")
		if err != nil {
			t.Fatalf("create hypertable %s: %v", table, err)
		}
		return
	}
	pgCreateBaseTimeTable(t, db, table, []string{"id", "ts"}, "PARTITION BY RANGE (ts)")
	_, err := db.Bun().ExecContext(ctx, "CREATE TABLE ? PARTITION OF ? DEFAULT",
		bun.Ident(table+"_default"), bun.Ident(table))
	if err != nil {
		t.Fatalf("create default partition of %s: %v", table, err)
	}
}

func pgTarget(name string, s *pgtest.Server) storagetest.Target {
	return storagetest.Target{Name: name, Config: s.Config(), CreateTimeTable: pgCreateTimeTable}
}

func TestCorePostgres(t *testing.T) {
	s := pgtest.Start(t, pgtest.Options{})
	storagetest.RunCore(t, pgTarget("postgres", s))
}

func TestCorePostgresTimescaleDB(t *testing.T) {
	s := pgtest.Start(t, pgtest.Options{TimescaleDB: true})
	storagetest.RunCore(t, pgTarget("postgres-timescaledb", s))
}

func TestCapabilitiesDetected(t *testing.T) {
	cases := []struct {
		name string
		opts pgtest.Options
		want storage.Capabilities
	}{
		{
			name: "plain",
			opts: pgtest.Options{},
			want: storage.Capabilities{TimescaleDB: false, Partitioning: true, NativeCompression: false},
		},
		{
			name: "timescaledb",
			opts: pgtest.Options{TimescaleDB: true},
			want: storage.Capabilities{TimescaleDB: true, Partitioning: true, NativeCompression: true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := pgtest.Start(t, tc.opts)
			db := storagetest.OpenTarget(t, s.Config())
			got := db.Capabilities()
			if got.TimescaleDB != tc.want.TimescaleDB {
				t.Errorf("TimescaleDB = %v, want %v", got.TimescaleDB, tc.want.TimescaleDB)
			}
			if got.Partitioning != tc.want.Partitioning {
				t.Errorf("Partitioning = %v, want %v", got.Partitioning, tc.want.Partitioning)
			}
			if got.NativeCompression != tc.want.NativeCompression {
				t.Errorf("NativeCompression = %v, want %v", got.NativeCompression, tc.want.NativeCompression)
			}
		})
	}
}

func TestPostgresDriverRegisteredWithPGDialect(t *testing.T) {
	s := pgtest.Start(t, pgtest.Options{})
	db := storagetest.OpenTarget(t, s.Config())
	if got := db.Engine(); got != storage.Postgres {
		t.Errorf("Engine = %q, want %q", got, storage.Postgres)
	}
	if got := db.Dialect().Engine(); got != storage.Postgres {
		t.Errorf("Dialect().Engine = %q, want %q", got, storage.Postgres)
	}
	if _, ok := db.Bun().Dialect().(*pgdialect.Dialect); !ok {
		t.Errorf("Bun dialect = %T, want *pgdialect.Dialect", db.Bun().Dialect())
	}
}

func TestPgtestConfig(t *testing.T) {
	s := pgtest.Start(t, pgtest.Options{})
	cfg := s.Config()
	if cfg.Engine != storage.Postgres {
		t.Errorf("Engine = %q, want %q", cfg.Engine, storage.Postgres)
	}
	if cfg.Host != "127.0.0.1" {
		t.Errorf("Host = %q, want 127.0.0.1", cfg.Host)
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		t.Errorf("Port = %d, want a TCP port", cfg.Port)
	}
	if cfg.User == "" {
		t.Errorf("User is empty, want the initdb superuser")
	}
	if cfg.Database != "postgres" {
		t.Errorf("Database = %q, want postgres", cfg.Database)
	}
}

func TestPgtestStopIsIdempotent(t *testing.T) {
	s := pgtest.Start(t, pgtest.Options{})
	cfg := s.Config()
	s.Stop()
	s.Stop()

	ctx := context.Background()
	db, err := storage.Open(ctx, cfg)
	if err != nil {
		return
	}
	pingErr := db.Ping(ctx)
	if closeErr := db.Close(); closeErr != nil {
		t.Errorf("Close: %v", closeErr)
	}
	if pingErr == nil {
		t.Errorf("Ping after Stop succeeded, want an error")
	}
}
