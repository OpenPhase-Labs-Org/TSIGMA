// ASSUMPTIONS:
// - containertest.Start returns a server whose Config() names a database
//   ("master") in which the default schema accepts CREATE TABLE.
// - Bun's Ident renders a quoted identifier SQL Server accepts in DDL.
// - go-mssqldb scans DATETIME2(6) into time.Time; it is compared after .UTC().
// - The dialect corrections pinned here are the DATETIME2(6) column type for
//   time.Time and AppendTime writing UTC with microseconds (decision 3, 7).

package mssql_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/containertest"
	_ "github.com/OpenPhase-Labs-Org/tsigma/internal/storage/mssql"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagetest"
)

func TestMain(m *testing.M) {
	containertest.Main(m)
}

// mssqlCreateTimeTable is the one place the SQL Server time-table columns
// are written.
func mssqlCreateTimeTable(t testing.TB, db *storage.DB, table string, partitioned bool) {
	t.Helper()
	ctx := context.Background()
	bdb := db.Bun()

	if !partitioned {
		t.Cleanup(func() {
			if _, err := bdb.ExecContext(context.Background(), "DROP TABLE IF EXISTS ?", bun.Ident(table)); err != nil {
				t.Errorf("drop table %s: %v", table, err)
			}
		})
		if _, err := bdb.ExecContext(ctx,
			"CREATE TABLE ? (id BIGINT NOT NULL, ts DATETIME2(6) NOT NULL, signal_id NVARCHAR(64) NOT NULL, val BIGINT NOT NULL, PRIMARY KEY (id))",
			bun.Ident(table)); err != nil {
			t.Fatalf("create table %s: %v", table, err)
		}
		return
	}

	pf := "pf_" + table + "_ts"
	ps := "ps_" + table + "_ts"
	t.Cleanup(func() {
		cctx := context.Background()
		if _, err := bdb.ExecContext(cctx, "DROP TABLE IF EXISTS ?", bun.Ident(table)); err != nil {
			t.Errorf("drop table %s: %v", table, err)
		}
		if _, err := bdb.ExecContext(cctx,
			"IF EXISTS (SELECT 1 FROM sys.partition_schemes WHERE name = ?) DROP PARTITION SCHEME ?",
			ps, bun.Ident(ps)); err != nil {
			t.Errorf("drop partition scheme %s: %v", ps, err)
		}
		if _, err := bdb.ExecContext(cctx,
			"IF EXISTS (SELECT 1 FROM sys.partition_functions WHERE name = ?) DROP PARTITION FUNCTION ?",
			pf, bun.Ident(pf)); err != nil {
			t.Errorf("drop partition function %s: %v", pf, err)
		}
	})
	if _, err := bdb.ExecContext(ctx,
		"CREATE PARTITION FUNCTION ? (DATETIME2(6)) AS RANGE RIGHT FOR VALUES ()",
		bun.Ident(pf)); err != nil {
		t.Fatalf("create partition function %s: %v", pf, err)
	}
	if _, err := bdb.ExecContext(ctx,
		"CREATE PARTITION SCHEME ? AS PARTITION ? ALL TO ([PRIMARY])",
		bun.Ident(ps), bun.Ident(pf)); err != nil {
		t.Fatalf("create partition scheme %s: %v", ps, err)
	}
	// "? (ts)" keeps the space: Bun reads "?(" as a named placeholder.
	if _, err := bdb.ExecContext(ctx,
		"CREATE TABLE ? (id BIGINT NOT NULL, ts DATETIME2(6) NOT NULL, signal_id NVARCHAR(64) NOT NULL, val BIGINT NOT NULL, PRIMARY KEY (id, ts)) ON ? (ts)",
		bun.Ident(table), bun.Ident(ps)); err != nil {
		t.Fatalf("create partitioned table %s: %v", table, err)
	}
}

func mssqlTarget(t testing.TB) storagetest.Target {
	t.Helper()
	c := containertest.Start(t, storage.MSSQL)
	return storagetest.Target{
		Name:            "mssql",
		Config:          c.Config(),
		CreateTimeTable: mssqlCreateTimeTable,
	}
}

func mssqlOpen(t *testing.T) *storage.DB {
	t.Helper()
	c := containertest.Start(t, storage.MSSQL)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := storage.Open(ctx, c.Config())
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db
}

func TestMSSQLCore(t *testing.T) {
	storagetest.RunCore(t, mssqlTarget(t))
}

func TestMSSQLQueries(t *testing.T) {
	storagetest.RunQueries(t, mssqlTarget(t))
}

func TestMSSQLOps(t *testing.T) {
	storagetest.RunOps(t, mssqlTarget(t))
}

func TestMSSQLOpenRegistersEngineAndBunDialect(t *testing.T) {
	db := mssqlOpen(t)
	if got := db.Engine(); got != storage.MSSQL {
		t.Errorf("Engine() = %q, want %q", got, storage.MSSQL)
	}
	if got := db.Dialect().Engine(); got != storage.MSSQL {
		t.Errorf("Dialect().Engine() = %q, want %q", got, storage.MSSQL)
	}
	if got := db.Bun().Dialect().Name(); got != dialect.MSSQL {
		t.Errorf("Bun().Dialect().Name() = %v, want %v", got, dialect.MSSQL)
	}
}

func TestMSSQLCapabilities(t *testing.T) {
	db := mssqlOpen(t)
	want := storage.Capabilities{TimescaleDB: false, Partitioning: true, NativeCompression: true}
	if got := db.Capabilities(); got != want {
		t.Errorf("Capabilities() = %+v, want %+v", got, want)
	}
}

func TestMSSQLOpenErrorNeverCarriesPassword(t *testing.T) {
	c := containertest.Start(t, storage.MSSQL)
	cfg := c.Config()
	cfg.Password = "Wrong9secret7tsigma"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := storage.Open(ctx, cfg)
	if err == nil {
		if cerr := db.Close(); cerr != nil {
			t.Errorf("close: %v", cerr)
		}
		t.Fatal("storage.Open with a wrong password succeeded, want an error")
	}
	if strings.Contains(err.Error(), cfg.Password) {
		t.Errorf("Open error contains the password: %v", err)
	}
}

type mssqlInstantProbe struct {
	bun.BaseModel `bun:"table:mssql_instant_probe"`

	ID int64     `bun:"id,pk"`
	At time.Time `bun:"at,notnull"`
}

func mssqlCreateInstantProbe(t *testing.T, db *storage.DB) {
	t.Helper()
	ctx := context.Background()
	bdb := db.Bun()
	if _, err := bdb.NewDropTable().Model((*mssqlInstantProbe)(nil)).IfExists().Exec(ctx); err != nil {
		t.Fatalf("drop probe table: %v", err)
	}
	if _, err := bdb.NewCreateTable().Model((*mssqlInstantProbe)(nil)).Exec(ctx); err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	t.Cleanup(func() {
		if _, err := bdb.NewDropTable().Model((*mssqlInstantProbe)(nil)).IfExists().Exec(context.Background()); err != nil {
			t.Errorf("drop probe table: %v", err)
		}
	})
}

// Correction: Bun's mssqldialect maps time.Time to DATETIME (about 3 ms);
// the engine's dialect maps it to DATETIME2(6).
func TestMSSQLCorrectionTimeColumnIsDatetime2Micro(t *testing.T) {
	db := mssqlOpen(t)
	mssqlCreateInstantProbe(t, db)

	var dataType string
	var precision sql.NullInt64
	err := db.Bun().QueryRowContext(context.Background(),
		"SELECT DATA_TYPE, DATETIME_PRECISION FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_NAME = ? AND COLUMN_NAME = ?",
		"mssql_instant_probe", "at").Scan(&dataType, &precision)
	if err != nil {
		t.Fatalf("read column type: %v", err)
	}
	if !strings.EqualFold(dataType, "datetime2") {
		t.Errorf("column type = %q, want datetime2", dataType)
	}
	if !precision.Valid || precision.Int64 != 6 {
		t.Errorf("column precision = %+v, want 6", precision)
	}
}

// Correction: Bun's mssqldialect AppendTime writes milliseconds and the
// zone's wall clock; the engine's dialect writes UTC with microseconds.
func TestMSSQLCorrectionTimeRoundTripsUTCMicroseconds(t *testing.T) {
	db := mssqlOpen(t)
	mssqlCreateInstantProbe(t, db)
	ctx := context.Background()

	cases := []struct {
		id int64
		at time.Time
	}{
		{1, time.Date(2026, 3, 8, 6, 30, 15, 123456789, time.FixedZone("UTC-5", -5*3600))},
		{2, time.Date(2026, 12, 31, 23, 59, 59, 999999000, time.FixedZone("UTC+9", 9*3600))},
		{3, time.Date(2026, 1, 1, 0, 0, 0, 1000, time.UTC)},
	}
	for _, tc := range cases {
		row := mssqlInstantProbe{ID: tc.id, At: tc.at}
		if _, err := db.Bun().NewInsert().Model(&row).Exec(ctx); err != nil {
			t.Fatalf("insert id %d: %v", tc.id, err)
		}
		var got mssqlInstantProbe
		if err := db.Bun().NewSelect().Model(&got).Where("id = ?", tc.id).Scan(ctx); err != nil {
			t.Fatalf("select id %d: %v", tc.id, err)
		}
		want := tc.at.UTC().Truncate(time.Microsecond)
		if !got.At.UTC().Equal(want) {
			t.Errorf("id %d: read back %v, want %v", tc.id, got.At.UTC(), want)
		}
	}
}
