package oracle_test

// ASSUMPTIONS:
// - The oracle package exports `Driver` (registered by init as `&Driver{}`), so the
//   registered driver can be recognised as `*oracle.Driver`.
// - `*storagetest.Fake` (from `storagetest.NewFake()`) satisfies `storage.Driver`, so it can be
//   swapped in briefly to read back the registered Oracle driver via `storage.SwapDriver`.
// - `schema.Dialect.Features()` returns a `feature.Feature` with a `Has(feature.Feature) bool`
//   method (Bun v1.3.0), used to pin the OffsetFetch correction on the Bun dialect.
// - `storage.Open` fails (rather than succeeding lazily) when the server is unreachable or the
//   password is wrong, because capabilities are detected once at Open.
// - `(*DB).InTx` returns the callback's error (possibly wrapped), so `errors.Is` finds it.
// - Every test may call `containertest.Start`; containertest shares or recycles the Oracle
//   container under `containertest.Main`.
// - In `ListPartitions`, the partition holding a row has Start <= row ts < End; only that
//   containment and End's exact day boundary are asserted, not how Start is derived.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/feature"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/containertest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/oracle"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagetest"
)

func TestMain(m *testing.M) {
	containertest.Main(m)
}

const oracleCorrTable = "oracle_corr_rows"

// oracleTimeRow is the Bun model for the time table created by oracleCreateTimeTable under the
// name oracleCorrTable.
type oracleTimeRow struct {
	bun.BaseModel `bun:"table:oracle_corr_rows"`

	ID       int64     `bun:"id,pk"`
	TS       time.Time `bun:"ts,notnull"`
	SignalID string    `bun:"signal_id,notnull"`
	Val      int64     `bun:"val,notnull"`
}

// oracleJSONRow is a Bun model with a map column; the dialect decides its column type.
type oracleJSONRow struct {
	bun.BaseModel `bun:"table:oracle_json_rows"`

	ID  int64          `bun:"id,pk"`
	Doc map[string]any `bun:"doc"`
}

func oracleCreateTimeTable(t testing.TB, db *storage.DB, table string, partitioned bool) {
	t.Helper()
	ctx := context.Background()
	q := `CREATE TABLE ? ("id" NUMBER(19) NOT NULL, "ts" TIMESTAMP(6) NOT NULL, ` +
		`"signal_id" VARCHAR2(64) NOT NULL, "val" NUMBER(19) NOT NULL, PRIMARY KEY ("id"))`
	if partitioned {
		q = `CREATE TABLE ? ("id" NUMBER(19) NOT NULL, "ts" TIMESTAMP(6) NOT NULL, ` +
			`"signal_id" VARCHAR2(64) NOT NULL, "val" NUMBER(19) NOT NULL, PRIMARY KEY ("id", "ts")) ` +
			`PARTITION BY RANGE ("ts") INTERVAL (NUMTODSINTERVAL(1, 'DAY')) ` +
			`(PARTITION "p0" VALUES LESS THAN (TIMESTAMP '2000-01-01 00:00:00'))`
	}
	if _, err := db.Bun().ExecContext(ctx, q, bun.Ident(table)); err != nil {
		t.Fatalf("create time table %q (partitioned=%v): %v", table, partitioned, err)
	}
	t.Cleanup(func() {
		if _, err := db.Bun().ExecContext(context.Background(), "DROP TABLE IF EXISTS ? PURGE", bun.Ident(table)); err != nil {
			t.Errorf("drop time table %q: %v", table, err)
		}
	})
}

// oracleOpenDB starts (or reuses) the Oracle container and opens the facade on it.
func oracleOpenDB(t *testing.T) (*storage.DB, storage.Config) {
	t.Helper()
	c := containertest.Start(t, storage.Oracle)
	cfg := c.Config()
	db, err := storage.Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("storage.Open(oracle): %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db, cfg
}

func oracleInsertTimeRow(t *testing.T, db *storage.DB, row oracleTimeRow) {
	t.Helper()
	if _, err := db.Bun().NewInsert().Model(&row).Exec(context.Background()); err != nil {
		t.Fatalf("insert row id=%d: %v", row.ID, err)
	}
}

func oracleCountTable(t *testing.T, db *storage.DB, table string) int64 {
	t.Helper()
	n, err := db.Bun().NewSelect().TableExpr("?", bun.Ident(table)).Count(context.Background())
	if err != nil {
		t.Fatalf("count %q: %v", table, err)
	}
	return n
}

func TestOracleConformance(t *testing.T) {
	c := containertest.Start(t, storage.Oracle)
	tg := storagetest.Target{
		Name:            "oracle",
		Config:          c.Config(),
		CreateTimeTable: oracleCreateTimeTable,
	}
	t.Run("core", func(t *testing.T) { storagetest.RunCore(t, tg) })
	t.Run("queries", func(t *testing.T) { storagetest.RunQueries(t, tg) })
	t.Run("ops", func(t *testing.T) { storagetest.RunOps(t, tg) })
}

func TestOracleOpenRegistersEngineAndBunDialect(t *testing.T) {
	prev := storage.SwapDriver(storage.Oracle, storagetest.NewFake())
	storage.SwapDriver(storage.Oracle, prev)
	if prev == nil {
		t.Fatal("no driver registered for storage.Oracle")
	}
	d, ok := prev.(*oracle.Driver)
	if !ok {
		t.Fatalf("registered Oracle driver is %T, want *oracle.Driver", prev)
	}
	bd := d.BunDialect()
	if bd == nil {
		t.Fatal("BunDialect() returned nil")
	}
	if !bd.Features().Has(feature.OffsetFetch) {
		t.Error("BunDialect() lacks feature.OffsetFetch")
	}
	if d.Dialect().Engine() != storage.Oracle {
		t.Errorf("Dialect().Engine() = %q, want %q", d.Dialect().Engine(), storage.Oracle)
	}

	db, _ := oracleOpenDB(t)
	if db.Engine() != storage.Oracle {
		t.Errorf("db.Engine() = %q, want %q", db.Engine(), storage.Oracle)
	}
	if db.Dialect().Engine() != storage.Oracle {
		t.Errorf("db.Dialect().Engine() = %q, want %q", db.Dialect().Engine(), storage.Oracle)
	}
	if err := db.Ping(context.Background()); err != nil {
		t.Errorf("Ping: %v", err)
	}
}

func TestOracleCapabilities(t *testing.T) {
	db, _ := oracleOpenDB(t)
	var opt string
	if err := db.Bun().QueryRowContext(context.Background(),
		"SELECT value FROM v$option WHERE parameter = ?", "Partitioning").Scan(&opt); err != nil {
		t.Fatalf("read v$option Partitioning: %v", err)
	}
	wantPartitioning := strings.EqualFold(strings.TrimSpace(opt), "TRUE")
	caps := db.Capabilities()
	if caps.Partitioning != wantPartitioning {
		t.Errorf("Partitioning = %v, want %v (v$option says %q)", caps.Partitioning, wantPartitioning, opt)
	}
	if caps.NativeCompression {
		t.Error("NativeCompression = true, want false")
	}
	if caps.TimescaleDB {
		t.Error("TimescaleDB = true, want false")
	}
}

func TestOracleOpenErrorNeverCarriesPassword(t *testing.T) {
	const secret = "Sup3rSecretNeverLeak42"
	_, live := oracleOpenDB(t)
	wrongPassword := live
	wrongPassword.Password = secret

	cases := []struct {
		name string
		cfg  storage.Config
	}{
		{
			name: "unreachable_server",
			cfg: storage.Config{
				Engine:   storage.Oracle,
				Host:     "127.0.0.1",
				Port:     1,
				User:     "system",
				Password: secret,
				Database: "FREEPDB1",
			},
		},
		{name: "wrong_password", cfg: wrongPassword},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, err := storage.Open(context.Background(), tc.cfg)
			if err == nil {
				if cerr := db.Close(); cerr != nil {
					t.Errorf("close: %v", cerr)
				}
				t.Fatal("storage.Open succeeded, want an error")
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error carries the password: %v", err)
			}
		})
	}
}

func TestOracleCorrectionLimitOffsetUsesOffsetFetch(t *testing.T) {
	db, _ := oracleOpenDB(t)
	oracleCreateTimeTable(t, db, oracleCorrTable, false)
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for i := int64(1); i <= 5; i++ {
		oracleInsertTimeRow(t, db, oracleTimeRow{ID: i, TS: base.Add(time.Duration(i) * time.Minute), SignalID: "sig", Val: i * 10})
	}
	var got []oracleTimeRow
	err := db.Bun().NewSelect().Model(&got).
		OrderExpr("? ASC", bun.Ident("id")).
		Limit(2).Offset(1).
		Scan(context.Background())
	if err != nil {
		t.Fatalf("select with Limit/Offset: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2", len(got))
	}
	if got[0].ID != 2 || got[1].ID != 3 {
		t.Errorf("ids = [%d %d], want [2 3]", got[0].ID, got[1].ID)
	}
}

func TestOracleCorrectionTimeArgumentIsUTC(t *testing.T) {
	db, _ := oracleOpenDB(t)
	oracleCreateTimeTable(t, db, oracleCorrTable, false)
	want := time.Date(2026, 12, 10, 13, 14, 15, 123456000, time.UTC)
	oracleInsertTimeRow(t, db, oracleTimeRow{ID: 1, TS: want, SignalID: "sig", Val: 1})

	zones := []*time.Location{
		time.UTC,
		time.FixedZone("plus5", 5*3600),
		time.FixedZone("minus7", -7*3600),
	}
	for _, loc := range zones {
		t.Run(loc.String(), func(t *testing.T) {
			n, err := db.Bun().NewSelect().Model((*oracleTimeRow)(nil)).
				Where("? = ?", bun.Ident("ts"), want.In(loc)).
				Count(context.Background())
			if err != nil {
				t.Fatalf("count by time argument: %v", err)
			}
			if n != 1 {
				t.Errorf("rows matching %v = %d, want 1", want.In(loc), n)
			}
		})
	}
}

func TestOracleCorrectionTimeRoundTripsUTCMicroseconds(t *testing.T) {
	db, _ := oracleOpenDB(t)
	oracleCreateTimeTable(t, db, oracleCorrTable, false)
	instant := time.Date(2026, 12, 10, 23, 59, 58, 987654321, time.UTC)
	loc := time.FixedZone("plus9", 9*3600)
	oracleInsertTimeRow(t, db, oracleTimeRow{ID: 1, TS: instant.In(loc), SignalID: "sig", Val: 1})

	var got oracleTimeRow
	if err := db.Bun().NewSelect().Model(&got).
		Where("? = ?", bun.Ident("id"), int64(1)).
		Scan(context.Background()); err != nil {
		t.Fatalf("select row: %v", err)
	}
	want := instant.Truncate(time.Microsecond)
	if !got.TS.UTC().Equal(want) {
		t.Errorf("ts = %v, want %v", got.TS.UTC(), want)
	}
}

func TestOracleCorrectionMapColumnIsNativeJSON(t *testing.T) {
	db, _ := oracleOpenDB(t)
	ctx := context.Background()
	if _, err := db.Bun().NewCreateTable().Model((*oracleJSONRow)(nil)).Exec(ctx); err != nil {
		t.Fatalf("create json table: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.Bun().ExecContext(context.Background(), "DROP TABLE IF EXISTS ? PURGE", bun.Ident("oracle_json_rows")); err != nil {
			t.Errorf("drop json table: %v", err)
		}
	})

	var dataType string
	if err := db.Bun().QueryRowContext(ctx,
		"SELECT DATA_TYPE FROM user_tab_columns WHERE TABLE_NAME = ? AND COLUMN_NAME = ?",
		"oracle_json_rows", "doc").Scan(&dataType); err != nil {
		t.Fatalf("read column type: %v", err)
	}
	if dataType != "JSON" {
		t.Errorf("doc column type = %q, want JSON", dataType)
	}

	in := oracleJSONRow{ID: 1, Doc: map[string]any{"a": "x", "b": "y"}}
	if _, err := db.Bun().NewInsert().Model(&in).Exec(ctx); err != nil {
		t.Fatalf("insert json row: %v", err)
	}
	var out oracleJSONRow
	if err := db.Bun().NewSelect().Model(&out).
		Where("? = ?", bun.Ident("id"), int64(1)).
		Scan(ctx); err != nil {
		t.Fatalf("select json row: %v", err)
	}
	if len(out.Doc) != 2 || out.Doc["a"] != "x" || out.Doc["b"] != "y" {
		t.Errorf("doc = %#v, want %#v", out.Doc, in.Doc)
	}
}

func TestOracleBulkInsertBatchesAcrossBoundary(t *testing.T) {
	db, _ := oracleOpenDB(t)
	const table = "oracle_bulk_rows"
	columns := []string{"id", "ts", "signal_id", "val"}
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.FixedZone("plus2", 2*3600))
	for _, size := range []int{1, 10000, 10001, 25000} {
		t.Run(time.Duration(size).String(), func(t *testing.T) {
			oracleCreateTimeTable(t, db, table, false)
			rows := make([][]any, size)
			for i := range rows {
				rows[i] = []any{int64(i + 1), base.Add(time.Duration(i) * time.Second), "sig", int64(i)}
			}
			var n int64
			err := db.InTx(context.Background(), storage.TxOptions{}, func(tx *storage.Tx) error {
				var berr error
				n, berr = tx.BulkInsert(context.Background(), table, columns, rows)
				return berr
			})
			if err != nil {
				t.Fatalf("BulkInsert %d rows: %v", size, err)
			}
			if n != int64(size) {
				t.Errorf("BulkInsert reported %d rows, want %d", n, size)
			}
			if got := oracleCountTable(t, db, table); got != int64(size) {
				t.Errorf("table holds %d rows, want %d", got, size)
			}
		})
	}
}

func TestOracleBulkInsertRollsBackWithTransaction(t *testing.T) {
	db, _ := oracleOpenDB(t)
	const table = "oracle_bulk_rows"
	oracleCreateTimeTable(t, db, table, false)
	columns := []string{"id", "ts", "signal_id", "val"}
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	rows := make([][]any, 12000)
	for i := range rows {
		rows[i] = []any{int64(i + 1), base.Add(time.Duration(i) * time.Second), "sig", int64(i)}
	}
	sentinel := errors.New("abort after bulk insert")
	err := db.InTx(context.Background(), storage.TxOptions{}, func(tx *storage.Tx) error {
		if _, berr := tx.BulkInsert(context.Background(), table, columns, rows); berr != nil {
			return berr
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("InTx error = %v, want %v", err, sentinel)
	}
	if got := oracleCountTable(t, db, table); got != 0 {
		t.Errorf("table holds %d rows after rollback, want 0", got)
	}
}

func TestOraclePartitionsAreIntervalPartitions(t *testing.T) {
	db, _ := oracleOpenDB(t)
	ctx := context.Background()
	oracleCreateTimeTable(t, db, oracleCorrTable, true)
	ts := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oracleInsertTimeRow(t, db, oracleTimeRow{ID: 1, TS: ts, SignalID: "sig", Val: 1})

	if err := db.EnsurePartition(ctx, oracleCorrTable, time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC), 24*time.Hour); err != nil {
		t.Errorf("EnsurePartition with the table's own interval: %v", err)
	}

	parts, err := db.ListPartitions(ctx, oracleCorrTable)
	if err != nil {
		t.Fatalf("ListPartitions: %v", err)
	}
	wantEnd := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	found := false
	for _, p := range parts {
		if p.End.UTC().Equal(wantEnd) {
			found = true
			if p.Name == "" {
				t.Error("system partition has an empty name")
			}
			if p.Start.UTC().After(ts) {
				t.Errorf("partition %q Start = %v, after row ts %v", p.Name, p.Start.UTC(), ts)
			}
		}
	}
	if !found {
		t.Errorf("no partition ends at %v; got %+v", wantEnd, parts)
	}
}
