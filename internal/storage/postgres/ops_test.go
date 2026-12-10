package postgres_test

// ASSUMPTIONS:
// - pgTarget(name, *pgtest.Server) and TestMain live in core_test.go and are reused, not redeclared.
// - Capabilities().TimescaleDB is false on the plain PostgreSQL target and true on the TimescaleDB target.
// - A hypertable needs the time column in every unique index, so the EnableTimeSeries table is created here with PRIMARY KEY (id, ts) instead of through the unpartitioned time-table hook.
// - TimescaleDB 2.x exposes timescaledb_information.hypertables (hypertable_name, compression_enabled), .jobs (proc_name, hypertable_name) and .dimensions (hypertable_name, column_name, time_interval); a compression policy is a policy_compression job.
// - "bad name; drop" is rejected by ValidIdentifier.
// - With Chunk = 24h, a hypertable's chunks cover [day, day+24h) in UTC (epoch aligned), so storagetest.RequireDayPartitions applies to them.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/postgres/pgtest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagetest"
)

func TestOpsPostgres(t *testing.T) {
	storagetest.RunOps(t, pgTarget("postgres", pgtest.Start(t, pgtest.Options{})))
}

func TestOpsPostgresTimescaleDB(t *testing.T) {
	storagetest.RunOps(t, pgTarget("postgres-timescaledb", pgtest.Start(t, pgtest.Options{TimescaleDB: true})))
}

// pgOpsCount runs a catalog count query with bound arguments.
func pgOpsCount(t testing.TB, db *storage.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.Bun().NewRaw(query, args...).Scan(context.Background(), &n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// pgOpsRelkind returns pg_class.relkind of table as text.
func pgOpsRelkind(t testing.TB, db *storage.DB, table string) string {
	t.Helper()
	var kind string
	if err := db.Bun().NewRaw("SELECT relkind::text FROM pg_class WHERE relname = ?", table).
		Scan(context.Background(), &kind); err != nil {
		t.Fatalf("relkind of %s: %v", table, err)
	}
	return kind
}

// pgOpsCreateSeriesTable creates a TimeRow-shaped table whose primary key
// includes the time column, as a hypertable requires.
func pgOpsCreateSeriesTable(t testing.TB, db *storage.DB, table string) {
	t.Helper()
	storagetest.DropTableAtCleanup(t, db, table)
	pgCreateBaseTimeTable(t, db, table, []string{"id", "ts"}, "")
}

func pgOpsSeriesSpec(table string) storage.TimeSeriesSpec {
	return storage.TimeSeriesSpec{
		Table:         table,
		TimeColumn:    "ts",
		Chunk:         24 * time.Hour,
		CompressAfter: 7 * 24 * time.Hour,
		SegmentBy:     []string{"signal_id"},
		OrderBy:       []string{"ts"},
	}
}

func TestEnableTimeSeriesTimescaleDB(t *testing.T) {
	ctx := context.Background()
	srv := pgtest.Start(t, pgtest.Options{TimescaleDB: true})
	db := storagetest.OpenTarget(t, srv.Config())
	if !db.Capabilities().TimescaleDB {
		t.Fatal("TimescaleDB target reports no TimescaleDB capability")
	}
	const table = "pg_ops_series"
	pgOpsCreateSeriesTable(t, db, table)

	for call := 1; call <= 2; call++ {
		if err := db.EnableTimeSeries(ctx, pgOpsSeriesSpec(table)); err != nil {
			t.Fatalf("EnableTimeSeries call %d: %v", call, err)
		}
	}
	if n := pgOpsCount(t, db,
		"SELECT count(*) FROM timescaledb_information.hypertables WHERE hypertable_name = ? AND compression_enabled",
		table); n != 1 {
		t.Errorf("compressed hypertables named %s = %d, want 1", table, n)
	}
	if n := pgOpsCount(t, db,
		"SELECT count(*) FROM timescaledb_information.jobs WHERE proc_name = 'policy_compression' AND hypertable_name = ?",
		table); n != 1 {
		t.Errorf("compression policies on %s = %d, want exactly 1 after two calls", table, n)
	}

	days := storagetest.OpsDays()
	storagetest.InsertTimeRows(t, db, table, []storagetest.TimeRow{
		{ID: 1, TS: days[0].Add(time.Hour), SignalID: "sig-1", Val: 1},
		{ID: 2, TS: days[1].Add(time.Hour), SignalID: "sig-1", Val: 2},
		{ID: 3, TS: days[2].Add(time.Hour), SignalID: "sig-1", Val: 3},
	})
	parts, err := db.ListPartitions(ctx, table)
	if err != nil {
		t.Fatalf("ListPartitions(%s): %v", table, err)
	}
	storagetest.RequireDayPartitions(t, parts, days)

	if err := db.DropPartition(ctx, table, parts[0]); err != nil {
		t.Fatalf("DropPartition(%+v): %v", parts[0], err)
	}
	if n := storagetest.CountTimeRowByID(t, db, table, 1); n != 0 {
		t.Errorf("row 1 (dropped chunk) count = %d, want 0", n)
	}
	if n := storagetest.CountAllTimeRows(t, db, table); n != 2 {
		t.Errorf("rows after dropping a chunk = %d, want 2", n)
	}
	after, err := db.ListPartitions(ctx, table)
	if err != nil {
		t.Fatalf("ListPartitions after drop: %v", err)
	}
	storagetest.RequireDayPartitions(t, after, days[1:])
}

func TestEnableTimeSeriesInvalidIdentifierTimescaleDB(t *testing.T) {
	ctx := context.Background()
	srv := pgtest.Start(t, pgtest.Options{TimescaleDB: true})
	db := storagetest.OpenTarget(t, srv.Config())
	const table = "pg_ops_series_bad"

	cases := []struct {
		name   string
		mutate func(*storage.TimeSeriesSpec)
	}{
		{name: "table", mutate: func(s *storage.TimeSeriesSpec) { s.Table = "bad name; drop" }},
		{name: "time column", mutate: func(s *storage.TimeSeriesSpec) { s.TimeColumn = "bad name; drop" }},
		{name: "segment by", mutate: func(s *storage.TimeSeriesSpec) { s.SegmentBy = []string{"bad name; drop"} }},
		{name: "order by", mutate: func(s *storage.TimeSeriesSpec) { s.OrderBy = []string{"bad name; drop"} }},
	}
	for _, tc := range cases {
		spec := pgOpsSeriesSpec(table)
		tc.mutate(&spec)
		if err := db.EnableTimeSeries(ctx, spec); !errors.Is(err, storage.ErrInvalidIdentifier) {
			t.Errorf("EnableTimeSeries with bad %s: err = %v, want ErrInvalidIdentifier", tc.name, err)
		}
	}
}

func TestEnableTimeSeriesUnavailablePostgres(t *testing.T) {
	ctx := context.Background()
	srv := pgtest.Start(t, pgtest.Options{})
	db := storagetest.OpenTarget(t, srv.Config())
	if db.Capabilities().TimescaleDB {
		t.Fatal("plain PostgreSQL target reports TimescaleDB")
	}
	const table = "pg_ops_series_plain"
	storagetest.NewTimeTable(t, db, pgTarget("postgres", srv), table, false)

	err := db.EnableTimeSeries(ctx, pgOpsSeriesSpec(table))
	if !errors.Is(err, storage.ErrUnavailable) {
		t.Fatalf("EnableTimeSeries on plain PostgreSQL: err = %v, want ErrUnavailable", err)
	}
	if kind := pgOpsRelkind(t, db, table); kind != "r" {
		t.Errorf("relkind of %s after unavailable EnableTimeSeries = %q, want %q (unchanged)", table, kind, "r")
	}
}

func TestCreateTimeTablePartitionedIsHypertableTimescaleDB(t *testing.T) {
	srv := pgtest.Start(t, pgtest.Options{TimescaleDB: true})
	db := storagetest.OpenTarget(t, srv.Config())
	const table = "pg_ops_hook_hyper"
	storagetest.NewTimeTable(t, db, pgTarget("postgres-timescaledb", srv), table, true)

	if n := pgOpsCount(t, db,
		"SELECT count(*) FROM timescaledb_information.hypertables WHERE hypertable_name = ?", table); n != 1 {
		t.Errorf("hypertables named %s = %d, want 1", table, n)
	}
	if n := pgOpsCount(t, db,
		"SELECT count(*) FROM timescaledb_information.dimensions WHERE hypertable_name = ? AND column_name = ? AND time_interval = INTERVAL '1 day'",
		table, "ts"); n != 1 {
		t.Errorf("1-day ts dimensions on %s = %d, want 1", table, n)
	}
	if kind := pgOpsRelkind(t, db, table); kind != "r" {
		t.Errorf("relkind of %s = %q, want %q (hypertable, not declarative)", table, kind, "r")
	}
}

func TestCreateTimeTablePartitionedIsDeclarativePostgres(t *testing.T) {
	srv := pgtest.Start(t, pgtest.Options{})
	db := storagetest.OpenTarget(t, srv.Config())
	const table = "pg_ops_hook_decl"
	storagetest.NewTimeTable(t, db, pgTarget("postgres", srv), table, true)

	if kind := pgOpsRelkind(t, db, table); kind != "p" {
		t.Errorf("relkind of %s = %q, want %q (declarative partitioned)", table, kind, "p")
	}
	if n := pgOpsCount(t, db,
		"SELECT count(*) FROM pg_partitioned_table pt JOIN pg_class c ON c.oid = pt.partrelid WHERE c.relname = ? AND pt.partstrat = 'r'",
		table); n != 1 {
		t.Errorf("RANGE partitioned tables named %s = %d, want 1", table, n)
	}
	if n := pgOpsCount(t, db,
		"SELECT count(*) FROM pg_class WHERE relname = ? AND relispartition", table+"_default"); n != 1 {
		t.Errorf("default partitions %s_default = %d, want 1", table, n)
	}
}
