// ASSUMPTIONS:
//   - storage.SwapDriver(engine, d) installs d and returns the driver previously registered for engine
//     (nil when none); the tests swap a zero mysql.Driver in and immediately swap the original back.
//   - mysql.Driver is the exported driver type (mssql/mssql.go pattern); *mysql.Driver satisfies storage.Driver.
//   - The wrapped Bun dialect's Init is a no-op, so calling it with a nil *sql.DB must not panic
//     (upstream mysqldialect.Init runs SELECT version() on it and panics).
//   - containertest.Start reuses one container per engine for the package and skips when podman is missing.
//   - storagetest.TimeRow maps id -> BIGINT, ts -> DATETIME(6), signal_id -> VARCHAR, val -> DOUBLE.
//   - The partitioned hook uses RANGE COLUMNS (ts) with a catch-all partition pmax VALUES LESS THAN (MAXVALUE);
//     Ensure splits new day partitions out of pmax and List reports p_YYYYMMDD[_Nd] partitions with UTC bounds.
//   - A multi-day partition of N days starting on YYYYMMDD is named p_YYYYMMDD_Nd (e.g. p_20261202_3d).
//   - MariaDB reports a JSON column in information_schema.COLUMNS as DATA_TYPE longtext; MySQL as json.
//   - The engine-mismatch error message names both engines in lower case or mixed case ("MariaDB", "mysql");
//     the test compares case-insensitively.
package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect"
	"github.com/uptrace/bun/dialect/feature"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/containertest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/mysql"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagetest"
)

func TestMain(m *testing.M) {
	containertest.Main(m)
}

var _ storage.Driver = (*mysql.Driver)(nil)

var mysqlEngines = []storage.Engine{storage.MySQL, storage.MariaDB}

// mysqlCreateTimeTable is the Target hook: id, ts, signal_id, val; PK (id), or (id, ts) when partitioned.
func mysqlCreateTimeTable(t testing.TB, db *storage.DB, table string, partitioned bool) {
	t.Helper()
	ctx := context.Background()
	query := "CREATE TABLE ? (? BIGINT NOT NULL, ? DATETIME(6) NOT NULL, ? VARCHAR(255) NOT NULL, ? DOUBLE NOT NULL, PRIMARY KEY (?))"
	args := []any{bun.Ident(table), bun.Ident("id"), bun.Ident("ts"), bun.Ident("signal_id"), bun.Ident("val"), bun.Ident("id")}
	if partitioned {
		query = "CREATE TABLE ? (? BIGINT NOT NULL, ? DATETIME(6) NOT NULL, ? VARCHAR(255) NOT NULL, ? DOUBLE NOT NULL, PRIMARY KEY (?, ?)) " +
			"PARTITION BY RANGE COLUMNS (?) (PARTITION ? VALUES LESS THAN (MAXVALUE))"
		args = []any{bun.Ident(table), bun.Ident("id"), bun.Ident("ts"), bun.Ident("signal_id"), bun.Ident("val"),
			bun.Ident("id"), bun.Ident("ts"), bun.Ident("ts"), bun.Ident("pmax")}
	}
	if _, err := db.Bun().ExecContext(ctx, query, args...); err != nil {
		t.Fatalf("create time table %s (partitioned=%v): %v", table, partitioned, err)
	}
	t.Cleanup(func() {
		if _, err := db.Bun().ExecContext(context.Background(), "DROP TABLE IF EXISTS ?", bun.Ident(table)); err != nil {
			t.Errorf("drop time table %s: %v", table, err)
		}
	})
}

func mysqlTarget(t testing.TB, e storage.Engine) storagetest.Target {
	t.Helper()
	c := containertest.Start(t, e)
	return storagetest.Target{
		Name:            string(e),
		Config:          c.Config(),
		CreateTimeTable: mysqlCreateTimeTable,
	}
}

func mysqlOpen(t testing.TB, e storage.Engine) *storage.DB {
	t.Helper()
	cfg := containertest.Start(t, e).Config()
	db, err := storage.Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open %s: %v", e, err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close %s: %v", e, err)
		}
	})
	return db
}

// mysqlRegisteredDriver returns the driver registered for e without changing the registry.
func mysqlRegisteredDriver(t *testing.T, e storage.Engine) storage.Driver {
	t.Helper()
	prev := storage.SwapDriver(e, &mysql.Driver{})
	storage.SwapDriver(e, prev)
	if prev == nil {
		t.Fatalf("no driver registered for %s", e)
	}
	return prev
}

func mysqlEachEngine(t *testing.T, fn func(t *testing.T, e storage.Engine)) {
	t.Helper()
	for _, e := range mysqlEngines {
		t.Run(string(e), func(t *testing.T) {
			fn(t, e)
		})
	}
}

func TestMySQLRegistersBothEngines(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		drv := mysqlRegisteredDriver(t, e)
		if got := drv.Dialect().Engine(); got != e {
			t.Errorf("Dialect().Engine() = %q, want %q", got, e)
		}
		if got := drv.BunDialect().Name(); got != dialect.MySQL {
			t.Errorf("BunDialect().Name() = %v, want %v", got, dialect.MySQL)
		}
	})
}

func TestMySQLBunDialectInitDoesNotQueryServer(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		d := mysqlRegisteredDriver(t, e).BunDialect()
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("BunDialect().Init touched the database (version sniff): %v", r)
			}
		}()
		d.Init(nil)
	})
}

func TestMySQLBunDialectFeatureSetFixedByEngine(t *testing.T) {
	mysqlOnly := []feature.Feature{feature.CTE, feature.WithValues, feature.DeleteTableAlias}
	mariaOnly := []feature.Feature{feature.CreateIndexIfNotExists, feature.DeleteReturning, feature.InsertReturning}
	tests := []struct {
		engine  storage.Engine
		present []feature.Feature
		absent  []feature.Feature
	}{
		{engine: storage.MySQL, present: mysqlOnly, absent: mariaOnly},
		{engine: storage.MariaDB, present: mariaOnly, absent: mysqlOnly},
	}
	for _, tc := range tests {
		t.Run(string(tc.engine), func(t *testing.T) {
			d := mysqlRegisteredDriver(t, tc.engine).BunDialect()
			got := d.Features()
			for i, f := range tc.present {
				if got&f == 0 {
					t.Errorf("present[%d]: feature %v missing for %s", i, f, tc.engine)
				}
			}
			for i, f := range tc.absent {
				if got&f != 0 {
					t.Errorf("absent[%d]: feature %v must not be set for %s", i, f, tc.engine)
				}
			}
		})
	}
}

func TestMySQLConformance(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		tg := mysqlTarget(t, e)
		t.Run("core", func(t *testing.T) { storagetest.RunCore(t, tg) })
		t.Run("queries", func(t *testing.T) { storagetest.RunQueries(t, tg) })
		t.Run("ops", func(t *testing.T) { storagetest.RunOps(t, tg) })
	})
}

func TestMySQLOpenRegistersEngineAndBunDialect(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		db := mysqlOpen(t, e)
		if got := db.Engine(); got != e {
			t.Errorf("Engine() = %q, want %q", got, e)
		}
		if got := db.Bun().Dialect().Name(); got != dialect.MySQL {
			t.Errorf("Bun dialect = %v, want %v", got, dialect.MySQL)
		}
	})
}

func TestMySQLCapabilities(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		got := mysqlOpen(t, e).Capabilities()
		want := storage.Capabilities{TimescaleDB: false, Partitioning: true, NativeCompression: false}
		if got != want {
			t.Errorf("Capabilities() = %+v, want %+v", got, want)
		}
	})
}

func TestMySQLOpenRejectsServerOfOtherEngine(t *testing.T) {
	tests := []struct {
		server     storage.Engine
		configured storage.Engine
	}{
		{server: storage.MariaDB, configured: storage.MySQL},
		{server: storage.MySQL, configured: storage.MariaDB},
	}
	for _, tc := range tests {
		t.Run(string(tc.server)+"_as_"+string(tc.configured), func(t *testing.T) {
			cfg := containertest.Start(t, tc.server).Config()
			cfg.Engine = tc.configured
			db, err := storage.Open(context.Background(), cfg)
			if err == nil {
				if cerr := db.Close(); cerr != nil {
					t.Errorf("close: %v", cerr)
				}
				t.Fatalf("Open %s server as %s succeeded, want error", tc.server, tc.configured)
			}
			if !errors.Is(err, storage.ErrInvalidConfig) {
				t.Errorf("err = %v, want wrapping storage.ErrInvalidConfig", err)
			}
			msg := strings.ToLower(err.Error())
			for _, name := range []string{"mysql", "mariadb"} {
				if !strings.Contains(msg, name) {
					t.Errorf("err %q does not name %s", err.Error(), name)
				}
			}
			if db != nil {
				t.Errorf("Open returned a non-nil DB with an error")
			}
		})
	}
}

func TestMySQLOpenErrorNeverCarriesPassword(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		const secret = "h-Wrong-Secret-4711"
		cfg := containertest.Start(t, e).Config()
		cfg.Password = secret
		db, err := storage.Open(context.Background(), cfg)
		if err == nil {
			if cerr := db.Close(); cerr != nil {
				t.Errorf("close: %v", cerr)
			}
			t.Fatalf("Open with a wrong password succeeded")
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("Open error carries the password: %q", err.Error())
		}
	})
}

type mysqlQualRow struct {
	bun.BaseModel `bun:"table:h_qual_row"`
	ID            int64 `bun:"id,pk"`
}

func TestMySQLNamespaceIsDatabaseAndQualifyIsDotted(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		ctx := context.Background()
		db := mysqlOpen(t, e)
		const ns = "h_qual_ns"
		t.Cleanup(func() {
			if _, err := db.Bun().ExecContext(context.Background(), "DROP DATABASE IF EXISTS ?", bun.Ident(ns)); err != nil {
				t.Errorf("drop database %s: %v", ns, err)
			}
		})
		for i := 0; i < 2; i++ {
			if err := db.CreateNamespace(ctx, ns); err != nil {
				t.Fatalf("CreateNamespace #%d: %v", i+1, err)
			}
		}
		var schemas int64
		if err := db.Bun().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", ns).Scan(&schemas); err != nil {
			t.Fatalf("count schemata: %v", err)
		}
		if schemas != 1 {
			t.Fatalf("databases named %s = %d, want 1", ns, schemas)
		}
		q, err := db.Dialect().Qualify(ns, "h_qual_row")
		if err != nil {
			t.Fatalf("Qualify: %v", err)
		}
		if _, err := db.Bun().NewCreateTable().Model((*mysqlQualRow)(nil)).ModelTableExpr("?", q).Exec(ctx); err != nil {
			t.Fatalf("create qualified table: %v", err)
		}
		var tables int64
		if err := db.Bun().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?",
			ns, "h_qual_row").Scan(&tables); err != nil {
			t.Fatalf("count tables: %v", err)
		}
		if tables != 1 {
			t.Errorf("table h_qual_row in database %s = %d, want 1", ns, tables)
		}
	})
}

func TestMySQLPartitionsAreNamedByStartDay(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		ctx := context.Background()
		db := mysqlOpen(t, e)
		const table = "h_part"
		mysqlCreateTimeTable(t, db, table, true)
		day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		if err := db.EnsurePartition(ctx, table, day, 24*time.Hour); err != nil {
			t.Fatalf("EnsurePartition 1d: %v", err)
		}
		next := day.AddDate(0, 0, 1)
		if err := db.EnsurePartition(ctx, table, next, 72*time.Hour); err != nil {
			t.Fatalf("EnsurePartition 3d: %v", err)
		}
		parts, err := db.ListPartitions(ctx, table)
		if err != nil {
			t.Fatalf("ListPartitions: %v", err)
		}
		want := []storage.Partition{
			{Name: "p_20261201", Start: day, End: day.Add(24 * time.Hour)},
			{Name: "p_20261202_3d", Start: next, End: next.Add(72 * time.Hour)},
		}
		for _, w := range want {
			found := false
			for _, p := range parts {
				if p.Name != w.Name {
					continue
				}
				found = true
				if !p.Start.UTC().Equal(w.Start) || !p.End.UTC().Equal(w.End) {
					t.Errorf("partition %s = [%v, %v), want [%v, %v)", w.Name, p.Start, p.End, w.Start, w.End)
				}
			}
			if !found {
				t.Errorf("partition %s not listed; got %+v", w.Name, parts)
			}
		}
		var n int64
		if err := db.Bun().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND PARTITION_NAME = ?",
			table, "p_20261201").Scan(&n); err != nil {
			t.Fatalf("count partitions: %v", err)
		}
		if n != 1 {
			t.Errorf("server partitions named p_20261201 = %d, want 1", n)
		}
	})
}

type mysqlProbeRow struct {
	bun.BaseModel `bun:"table:h_probe"`
	ID            int64          `bun:"id,pk"`
	TS            time.Time      `bun:"ts,notnull"`
	Meta          map[string]any `bun:"meta"`
}

func mysqlCreateProbeTable(t *testing.T, db *storage.DB) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Bun().NewCreateTable().Model((*mysqlProbeRow)(nil)).Exec(ctx); err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.Bun().NewDropTable().Model((*mysqlProbeRow)(nil)).IfExists().Exec(context.Background()); err != nil {
			t.Errorf("drop probe table: %v", err)
		}
	})
}

func mysqlColumnInfo(t *testing.T, db *storage.DB, column string) (string, sql.NullInt64) {
	t.Helper()
	var dataType string
	var precision sql.NullInt64
	if err := db.Bun().QueryRowContext(context.Background(),
		"SELECT DATA_TYPE, DATETIME_PRECISION FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND COLUMN_NAME = ?",
		"h_probe", column).Scan(&dataType, &precision); err != nil {
		t.Fatalf("read column %s info: %v", column, err)
	}
	return strings.ToLower(dataType), precision
}

func TestMySQLCorrectionTimeColumnHasMicroseconds(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		db := mysqlOpen(t, e)
		mysqlCreateProbeTable(t, db)
		dataType, precision := mysqlColumnInfo(t, db, "ts")
		if dataType != "datetime" {
			t.Errorf("ts DATA_TYPE = %q, want datetime", dataType)
		}
		if !precision.Valid || precision.Int64 != 6 {
			t.Errorf("ts DATETIME_PRECISION = %+v, want 6", precision)
		}
	})
}

func TestMySQLCorrectionTimeRoundTripsUTCMicroseconds(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		ctx := context.Background()
		db := mysqlOpen(t, e)
		mysqlCreateProbeTable(t, db)
		in := time.Date(2026, 12, 10, 10, 4, 5, 123456000, time.UTC)
		row := mysqlProbeRow{ID: 1, TS: in, Meta: map[string]any{"k": "v"}}
		if _, err := db.Bun().NewInsert().Model(&row).Exec(ctx); err != nil {
			t.Fatalf("insert: %v", err)
		}
		var got mysqlProbeRow
		if err := db.Bun().NewSelect().Model(&got).Where("? = ?", bun.Ident("id"), int64(1)).Scan(ctx); err != nil {
			t.Fatalf("select: %v", err)
		}
		if !got.TS.UTC().Equal(in) {
			t.Errorf("ts = %v, want %v", got.TS.UTC(), in)
		}
	})
}

func TestMySQLCorrectionTimeArgumentIsUTC(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		ctx := context.Background()
		db := mysqlOpen(t, e)
		mysqlCreateProbeTable(t, db)
		zone := time.FixedZone("plus5", 5*60*60)
		in := time.Date(2026, 12, 10, 15, 4, 5, 0, zone)
		row := mysqlProbeRow{ID: 1, TS: in, Meta: map[string]any{"k": "v"}}
		if _, err := db.Bun().NewInsert().Model(&row).Exec(ctx); err != nil {
			t.Fatalf("insert: %v", err)
		}
		var got mysqlProbeRow
		if err := db.Bun().NewSelect().Model(&got).Where("? = ?", bun.Ident("id"), int64(1)).Scan(ctx); err != nil {
			t.Fatalf("select: %v", err)
		}
		if !got.TS.Equal(in) {
			t.Errorf("stored instant = %v, want %v", got.TS.UTC(), in.UTC())
		}
		n, err := db.Bun().NewSelect().Model((*mysqlProbeRow)(nil)).Where("? = ?", bun.Ident("ts"), in.UTC()).Count(ctx)
		if err != nil {
			t.Fatalf("count by UTC instant: %v", err)
		}
		if n != 1 {
			t.Errorf("rows matching UTC instant = %d, want 1", n)
		}
	})
}

func TestMySQLCorrectionMapColumnIsNativeJSON(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		ctx := context.Background()
		db := mysqlOpen(t, e)
		mysqlCreateProbeTable(t, db)
		dataType, _ := mysqlColumnInfo(t, db, "meta")
		want := "json"
		if e == storage.MariaDB {
			want = "longtext"
		}
		if dataType != want {
			t.Errorf("meta DATA_TYPE = %q, want %q", dataType, want)
		}
		row := mysqlProbeRow{ID: 1, TS: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), Meta: map[string]any{"k": "v", "n": 2.5}}
		if _, err := db.Bun().NewInsert().Model(&row).Exec(ctx); err != nil {
			t.Fatalf("insert: %v", err)
		}
		var got mysqlProbeRow
		if err := db.Bun().NewSelect().Model(&got).Where("? = ?", bun.Ident("id"), int64(1)).Scan(ctx); err != nil {
			t.Fatalf("select: %v", err)
		}
		if got.Meta["k"] != "v" || got.Meta["n"] != 2.5 {
			t.Errorf("meta = %v, want map[k:v n:2.5]", got.Meta)
		}
		bad := "not json"
		if _, err := db.Bun().ExecContext(ctx, "UPDATE ? SET ? = ? WHERE ? = ?",
			bun.Ident("h_probe"), bun.Ident("meta"), bad, bun.Ident("id"), int64(1)); err == nil {
			t.Errorf("storing invalid JSON in meta succeeded, want a JSON column to reject it")
		}
	})
}

func mysqlBulkRows(n int) [][]any {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rows := make([][]any, n)
	for i := range rows {
		rows[i] = []any{int64(i + 1), base.Add(time.Duration(i) * time.Second), "sig-1", float64(i)}
	}
	return rows
}

func mysqlCountRows(t *testing.T, db *storage.DB, table string) int64 {
	t.Helper()
	n, err := db.Bun().NewSelect().TableExpr("?", bun.Ident(table)).Count(context.Background())
	if err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestMySQLBulkInsertBatchesAcrossPlaceholderLimit(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		ctx := context.Background()
		db := mysqlOpen(t, e)
		const table = "h_bulk"
		mysqlCreateTimeTable(t, db, table, false)
		// 4 columns x 20000 rows = 80000 placeholders, over the 65535 per-statement limit.
		const n = 20000
		var inserted int64
		err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
			got, err := tx.BulkInsert(ctx, table, []string{"id", "ts", "signal_id", "val"}, mysqlBulkRows(n))
			inserted = got
			return err
		})
		if err != nil {
			t.Fatalf("BulkInsert: %v", err)
		}
		if inserted != n {
			t.Errorf("BulkInsert returned %d, want %d", inserted, n)
		}
		if got := mysqlCountRows(t, db, table); got != n {
			t.Errorf("rows in %s = %d, want %d", table, got, n)
		}
	})
}

func TestMySQLBulkInsertRollsBackWithTransaction(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		ctx := context.Background()
		db := mysqlOpen(t, e)
		const table = "h_bulk_rb"
		mysqlCreateTimeTable(t, db, table, false)
		errAbort := errors.New("abort after bulk insert")
		err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
			got, err := tx.BulkInsert(ctx, table, []string{"id", "ts", "signal_id", "val"}, mysqlBulkRows(17000))
			if err != nil {
				return err
			}
			if got != 17000 {
				t.Errorf("BulkInsert returned %d, want 17000", got)
			}
			return errAbort
		})
		if !errors.Is(err, errAbort) {
			t.Fatalf("InTx err = %v, want %v", err, errAbort)
		}
		if got := mysqlCountRows(t, db, table); got != 0 {
			t.Errorf("rows in %s after rollback = %d, want 0", table, got)
		}
	})
}
