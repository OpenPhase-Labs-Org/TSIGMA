package storagetest

// Shared conformance suites for live storage engines. Imported only by
// _test.go files of the engine packages.
//
// ASSUMPTIONS:
// - Rows used by LookbackPredicate and DeleteWindow are stamped from the test
//   host clock; the server under test runs on the same host (or a container on
//   it), so a 1 h / 3 h spread is far outside any clock skew.
// - Purge deletes rows whose column is strictly before Cutoff; no row is placed
//   exactly on Cutoff.
// - The table name handed to CreateTimeTable is a plain lower-case identifier
//   and the hook creates it in the connection's default namespace.
// - When partitioned is true the hook creates a table that accepts any ts
//   (for example with a default partition), so rows insert without Ensure.
// - A table created with Bun from TimeRow under Qualify(ns, table) uses the
//   engine's Bun dialect for column types (decision 13).

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// Target is one live engine configuration a shared suite runs against.
type Target struct {
	Name   string
	Config storage.Config
	// CreateTimeTable creates table with the columns of TimeRow: id (64-bit
	// integer primary key, combined with ts where partitioning requires it),
	// ts (timezone-aware instant, UTC), signal_id (string up to 64) and val
	// (64-bit integer). It is the only place a suite's SQL text lives.
	CreateTimeTable func(t testing.TB, db *storage.DB, table string, partitioned bool)
}

// TimeRow is the Bun model of the shared time table.
type TimeRow struct {
	bun.BaseModel `bun:"table:storagetest_time_rows,alias:tr"`

	ID       int64     `bun:"id,pk"`
	TS       time.Time `bun:"ts,notnull"`
	SignalID string    `bun:"signal_id,notnull"`
	Val      int64     `bun:"val,notnull"`
}

// OpenTarget opens cfg through the facade and closes it at test cleanup.
func OpenTarget(t testing.TB, cfg storage.Config) *storage.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), cfg)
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

// NewTimeTable creates table through the target hook and drops it at cleanup.
func NewTimeTable(t testing.TB, db *storage.DB, tg Target, table string, partitioned bool) {
	t.Helper()
	if tg.CreateTimeTable == nil {
		t.Fatalf("target %q has no CreateTimeTable hook", tg.Name)
	}
	tg.CreateTimeTable(t, db, table, partitioned)
	DropTableAtCleanup(t, db, table)
}

// DropTableAtCleanup drops table, if it exists, at test cleanup.
func DropTableAtCleanup(t testing.TB, db *storage.DB, table string) {
	t.Helper()
	t.Cleanup(func() {
		_, err := db.Bun().NewDropTable().Table(table).IfExists().Exec(context.Background())
		if err != nil {
			t.Errorf("drop %s: %v", table, err)
		}
	})
}

// InsertTimeRows writes rows into table through Bun.
func InsertTimeRows(t testing.TB, db *storage.DB, table string, rows []TimeRow) {
	t.Helper()
	_, err := db.Bun().NewInsert().Model(&rows).ModelTableExpr("?", bun.Ident(table)).Exec(context.Background())
	if err != nil {
		t.Fatalf("insert into %s: %v", table, err)
	}
}

// CountTimeRowsWhere counts the rows of table matching the Bun Where clause.
func CountTimeRowsWhere(t testing.TB, db *storage.DB, table string, query string, args ...any) int64 {
	t.Helper()
	n, err := db.Bun().NewSelect().TableExpr("?", bun.Ident(table)).Where(query, args...).Count(context.Background())
	if err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// CountTimeRowByID counts the rows of table whose id is id (0 or 1).
func CountTimeRowByID(t testing.TB, db *storage.DB, table string, id int64) int64 {
	t.Helper()
	return CountTimeRowsWhere(t, db, table, "? = ?", bun.Ident("id"), id)
}

// CountAllTimeRows counts every row of table.
func CountAllTimeRows(t testing.TB, db *storage.DB, table string) int64 {
	t.Helper()
	return CountTimeRowsWhere(t, db, table, "? > ?", bun.Ident("id"), int64(0))
}

// EpochFloor truncates ts to a multiple of d since the Unix epoch, in UTC.
func EpochFloor(ts time.Time, d time.Duration) time.Time {
	ns := ts.UnixNano()
	step := d.Nanoseconds()
	return time.Unix(0, ns-ns%step).UTC()
}

func coreRow(id int64, ts time.Time) TimeRow {
	return TimeRow{ID: id, TS: ts.UTC().Truncate(time.Microsecond), SignalID: "sig-1", Val: id * 10}
}

func corePartitionModes(db *storage.DB) []bool {
	if db.Capabilities().Partitioning {
		return []bool{false, true}
	}
	return []bool{false}
}

func corePartSuffix(partitioned bool) string {
	if partitioned {
		return "_part"
	}
	return ""
}

func scanCoreUser(t testing.TB, bt bun.Tx, d storage.Dialect, table string) sql.NullString {
	t.Helper()
	var u sql.NullString
	err := bt.NewSelect().
		TableExpr("?", bun.Ident(table)).
		ColumnExpr("?", d.CurrentUser()).
		Where("? = ?", bun.Ident("id"), int64(1)).
		Scan(context.Background(), &u)
	if err != nil {
		t.Fatalf("select current user: %v", err)
	}
	return u
}

func requireInvalidIdentifier(t testing.TB, what string, err error) {
	t.Helper()
	if !errors.Is(err, storage.ErrInvalidIdentifier) {
		t.Errorf("%s: err = %v, want wrapping storage.ErrInvalidIdentifier", what, err)
	}
}

// RunCore runs the core conformance suite against tg: connection, namespaces,
// transactions, time SQL, purge and the transaction user.
func RunCore(t *testing.T, tg Target) {
	t.Helper()

	t.Run("open_ping_close", func(t *testing.T) {
		ctx := context.Background()
		db, err := storage.Open(ctx, tg.Config)
		if err != nil {
			t.Fatalf("storage.Open: %v", err)
		}
		pingErr := db.Ping(ctx)
		closeErr := db.Close()
		if pingErr != nil {
			t.Errorf("Ping: %v", pingErr)
		}
		if closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})

	t.Run("create_namespace_idempotent_and_qualify", func(t *testing.T) {
		ctx := context.Background()
		db := OpenTarget(t, tg.Config)
		const ns = "core_ns"
		if err := db.CreateNamespace(ctx, ns); err != nil {
			t.Fatalf("CreateNamespace first: %v", err)
		}
		if err := db.CreateNamespace(ctx, ns); err != nil {
			t.Fatalf("CreateNamespace second: %v", err)
		}
		q, err := db.Dialect().Qualify(ns, "core_ns_rows")
		if err != nil {
			t.Fatalf("Qualify: %v", err)
		}
		if _, err := db.Bun().NewCreateTable().Model((*TimeRow)(nil)).ModelTableExpr("?", q).Exec(ctx); err != nil {
			t.Fatalf("create qualified table: %v", err)
		}
		t.Cleanup(func() {
			_, err := db.Bun().NewDropTable().Model((*TimeRow)(nil)).ModelTableExpr("?", q).IfExists().Exec(context.Background())
			if err != nil {
				t.Errorf("drop qualified table: %v", err)
			}
		})
		rows := []TimeRow{coreRow(1, time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC))}
		if _, err := db.Bun().NewInsert().Model(&rows).ModelTableExpr("?", q).Exec(ctx); err != nil {
			t.Fatalf("insert qualified: %v", err)
		}
		var val int64
		err = db.Bun().NewSelect().TableExpr("?", q).Column("val").
			Where("? = ?", bun.Ident("id"), int64(1)).Scan(ctx, &val)
		if err != nil {
			t.Fatalf("select qualified: %v", err)
		}
		if val != 10 {
			t.Errorf("val = %d, want 10", val)
		}
	})

	t.Run("in_tx_commit_and_rollback", func(t *testing.T) {
		ctx := context.Background()
		db := OpenTarget(t, tg.Config)
		const table = "core_tx"
		NewTimeTable(t, db, tg, table, false)
		at := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)

		err := db.InTx(ctx, storage.TxOptions{}, func(stx *storage.Tx) error {
			rows := []TimeRow{coreRow(1, at)}
			_, err := stx.Bun().NewInsert().Model(&rows).ModelTableExpr("?", bun.Ident(table)).Exec(ctx)
			return err
		})
		if err != nil {
			t.Fatalf("committed InTx: %v", err)
		}

		sentinel := errors.New("roll back please")
		err = db.InTx(ctx, storage.TxOptions{}, func(stx *storage.Tx) error {
			rows := []TimeRow{coreRow(2, at)}
			if _, err := stx.Bun().NewInsert().Model(&rows).ModelTableExpr("?", bun.Ident(table)).Exec(ctx); err != nil {
				return err
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("rolled-back InTx err = %v, want %v", err, sentinel)
		}

		if n := CountTimeRowByID(t, db, table, 1); n != 1 {
			t.Errorf("committed row count = %d, want 1", n)
		}
		if n := CountTimeRowByID(t, db, table, 2); n != 0 {
			t.Errorf("rolled-back row count = %d, want 0", n)
		}
	})

	t.Run("time_bucket_epoch_aligned_utc", func(t *testing.T) {
		ctx := context.Background()
		db := OpenTarget(t, tg.Config)
		const table = "core_bucket"
		NewTimeTable(t, db, tg, table, false)
		instants := []time.Time{
			time.Date(2026, 3, 8, 6, 59, 59, 500000000, time.UTC),
			time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC),
			time.Date(2026, 3, 8, 7, 14, 59, 0, time.UTC),
			time.Date(2026, 3, 8, 7, 15, 0, 0, time.UTC),
			time.Date(2026, 3, 8, 23, 59, 59, 0, time.UTC),
		}
		rows := make([]TimeRow, 0, len(instants))
		for i, ts := range instants {
			rows = append(rows, coreRow(int64(i+1), ts))
		}
		InsertTimeRows(t, db, table, rows)

		buckets := []storage.Bucket{
			storage.Minute, storage.FiveMinutes, storage.FifteenMinutes,
			storage.ThirtyMinutes, storage.Hour, storage.Day,
		}
		for _, b := range buckets {
			expr, err := db.Dialect().TimeBucket("ts", b)
			if err != nil {
				t.Fatalf("TimeBucket(%v): %v", b.Duration(), err)
			}
			for i, ts := range instants {
				var got time.Time
				err := db.Bun().NewSelect().
					TableExpr("?", bun.Ident(table)).
					ColumnExpr("?", expr).
					Where("? = ?", bun.Ident("id"), int64(i+1)).
					Scan(ctx, &got)
				if err != nil {
					t.Fatalf("select bucket %v of %v: %v", b.Duration(), ts, err)
				}
				want := EpochFloor(ts, b.Duration())
				if g := got.UTC().Truncate(time.Microsecond); !g.Equal(want) {
					t.Errorf("bucket %v of %v = %v, want %v", b.Duration(), ts, g, want)
				}
			}
		}
	})

	t.Run("lookback_predicate_server_clock", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		const table = "core_lookback"
		NewTimeTable(t, db, tg, table, false)
		now := time.Now().UTC()
		InsertTimeRows(t, db, table, []TimeRow{
			coreRow(1, now.Add(-1*time.Hour)),
			coreRow(3, now.Add(-3*time.Hour)),
		})
		pred, err := db.Dialect().LookbackPredicate("ts", 2)
		if err != nil {
			t.Fatalf("LookbackPredicate: %v", err)
		}
		if n := CountTimeRowsWhere(t, db, table, "? AND ? = ?", pred, bun.Ident("id"), int64(1)); n != 1 {
			t.Errorf("1 h row selected %d times, want 1", n)
		}
		if n := CountTimeRowsWhere(t, db, table, "? AND ? = ?", pred, bun.Ident("id"), int64(3)); n != 0 {
			t.Errorf("3 h row selected %d times, want 0", n)
		}
	})

	t.Run("delete_window", func(t *testing.T) {
		ctx := context.Background()
		db := OpenTarget(t, tg.Config)
		for _, partitioned := range corePartitionModes(db) {
			table := "core_window" + corePartSuffix(partitioned)
			NewTimeTable(t, db, tg, table, partitioned)
			now := time.Now().UTC()
			InsertTimeRows(t, db, table, []TimeRow{
				coreRow(1, now.Add(-1*time.Hour)),
				coreRow(3, now.Add(-3*time.Hour)),
			})
			n, err := db.DeleteWindow(ctx, table, "ts", 2)
			if err != nil {
				t.Fatalf("%s: DeleteWindow: %v", table, err)
			}
			if n != 1 {
				t.Errorf("%s: DeleteWindow deleted %d, want 1", table, n)
			}
			if c := CountTimeRowByID(t, db, table, 1); c != 0 {
				t.Errorf("%s: 1 h row still present (%d)", table, c)
			}
			if c := CountTimeRowByID(t, db, table, 3); c != 1 {
				t.Errorf("%s: 3 h row count = %d, want 1", table, c)
			}
		}
	})

	t.Run("purge_batches", func(t *testing.T) {
		ctx := context.Background()
		db := OpenTarget(t, tg.Config)
		cutoff := time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC)
		for _, partitioned := range corePartitionModes(db) {
			table := "core_purge" + corePartSuffix(partitioned)
			NewTimeTable(t, db, tg, table, partitioned)
			rows := make([]TimeRow, 0, 14)
			for i := 0; i < 10; i++ {
				rows = append(rows, coreRow(int64(i+1), cutoff.Add(-time.Duration(i+1)*time.Hour)))
			}
			for i := 0; i < 4; i++ {
				rows = append(rows, coreRow(int64(i+11), cutoff.Add(time.Duration(i+1)*time.Minute)))
			}
			InsertTimeRows(t, db, table, rows)
			n, err := db.Purge(ctx, storage.PurgeOptions{Table: table, Column: "ts", Cutoff: cutoff, BatchSize: 3})
			if err != nil {
				t.Fatalf("%s: Purge: %v", table, err)
			}
			if n != 10 {
				t.Errorf("%s: Purge deleted %d, want 10", table, n)
			}
			if c := CountAllTimeRows(t, db, table); c != 4 {
				t.Errorf("%s: rows left = %d, want 4", table, c)
			}
			if c := CountTimeRowsWhere(t, db, table, "? < ?", bun.Ident("ts"), cutoff); c != 0 {
				t.Errorf("%s: rows older than cutoff left = %d, want 0", table, c)
			}
		}
	})

	t.Run("current_user_scoped_to_transaction", func(t *testing.T) {
		ctx := context.Background()
		db := OpenTarget(t, tg.Config)
		const table = "core_user"
		NewTimeTable(t, db, tg, table, false)
		InsertTimeRows(t, db, table, []TimeRow{coreRow(1, time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC))})

		cfg := tg.Config
		cfg.MaxOpenConns = 1
		cfg.MaxIdleConns = 1
		one := OpenTarget(t, cfg)

		var inside sql.NullString
		err := one.InTx(ctx, storage.TxOptions{User: "alice"}, func(stx *storage.Tx) error {
			inside = scanCoreUser(t, stx.Bun(), stx.Dialect(), table)
			return nil
		})
		if err != nil {
			t.Fatalf("InTx alice: %v", err)
		}
		if !inside.Valid || inside.String != "alice" {
			t.Errorf("CurrentUser inside alice tx = %+v, want alice", inside)
		}

		var after sql.NullString
		err = one.InTx(ctx, storage.TxOptions{}, func(stx *storage.Tx) error {
			after = scanCoreUser(t, stx.Bun(), stx.Dialect(), table)
			return nil
		})
		if err != nil {
			t.Fatalf("InTx after commit: %v", err)
		}
		if after.Valid {
			t.Errorf("CurrentUser after committed alice tx = %q, want NULL", after.String)
		}

		sentinel := errors.New("roll back alice")
		err = one.InTx(ctx, storage.TxOptions{User: "alice"}, func(stx *storage.Tx) error {
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("rolled-back InTx err = %v, want %v", err, sentinel)
		}

		var afterRollback sql.NullString
		err = one.InTx(ctx, storage.TxOptions{}, func(stx *storage.Tx) error {
			afterRollback = scanCoreUser(t, stx.Bun(), stx.Dialect(), table)
			return nil
		})
		if err != nil {
			t.Fatalf("InTx after rollback: %v", err)
		}
		if afterRollback.Valid {
			t.Errorf("CurrentUser after rolled-back alice tx = %q, want NULL", afterRollback.String)
		}
	})

	t.Run("invalid_identifier_rejected_and_nothing_runs", func(t *testing.T) {
		ctx := context.Background()
		db := OpenTarget(t, tg.Config)
		const table = "core_badident"
		NewTimeTable(t, db, tg, table, false)
		now := time.Now().UTC()
		InsertTimeRows(t, db, table, []TimeRow{
			coreRow(1, now.Add(-1*time.Hour)),
			coreRow(2, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)),
		})

		bads := []string{"", `bad"name`, "x; drop table y", strings.Repeat("a", 64)}
		d := db.Dialect()
		for _, bad := range bads {
			_, err := d.Qualify(bad, "t")
			requireInvalidIdentifier(t, "Qualify namespace "+bad, err)
			_, err = d.Qualify("ns", bad)
			requireInvalidIdentifier(t, "Qualify table "+bad, err)
			_, err = d.TimeBucket(bad, storage.Minute)
			requireInvalidIdentifier(t, "TimeBucket "+bad, err)
			_, err = d.LookbackPredicate(bad, 2)
			requireInvalidIdentifier(t, "LookbackPredicate "+bad, err)
			_, err = d.CreateNamespaceSQL(bad)
			requireInvalidIdentifier(t, "CreateNamespaceSQL "+bad, err)
			_, err = d.DeleteWindowSQL(bad, "ts", 2)
			requireInvalidIdentifier(t, "DeleteWindowSQL table "+bad, err)
			_, err = d.DeleteWindowSQL(table, bad, 2)
			requireInvalidIdentifier(t, "DeleteWindowSQL column "+bad, err)
			_, err = d.PurgeBatchSQL(bad, "ts", 3)
			requireInvalidIdentifier(t, "PurgeBatchSQL table "+bad, err)
			_, err = d.PurgeBatchSQL(table, bad, 3)
			requireInvalidIdentifier(t, "PurgeBatchSQL column "+bad, err)

			err = db.CreateNamespace(ctx, bad)
			requireInvalidIdentifier(t, "CreateNamespace "+bad, err)
			n, err := db.DeleteWindow(ctx, bad, "ts", 2)
			requireInvalidIdentifier(t, "DeleteWindow table "+bad, err)
			if n != 0 {
				t.Errorf("DeleteWindow table %q deleted %d, want 0", bad, n)
			}
			n, err = db.DeleteWindow(ctx, table, bad, 2)
			requireInvalidIdentifier(t, "DeleteWindow column "+bad, err)
			if n != 0 {
				t.Errorf("DeleteWindow column %q deleted %d, want 0", bad, n)
			}
		}

		cutoff := time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC)
		n, err := db.Purge(ctx, storage.PurgeOptions{Table: `bad"name`, Column: "ts", Cutoff: cutoff, BatchSize: 3})
		requireInvalidIdentifier(t, "Purge table", err)
		if n != 0 {
			t.Errorf("Purge bad table deleted %d, want 0", n)
		}
		n, err = db.Purge(ctx, storage.PurgeOptions{Table: table, Column: `bad"name`, Cutoff: cutoff, BatchSize: 3})
		requireInvalidIdentifier(t, "Purge column", err)
		if n != 0 {
			t.Errorf("Purge bad column deleted %d, want 0", n)
		}

		if c := CountAllTimeRows(t, db, table); c != 2 {
			t.Errorf("rows after rejected calls = %d, want 2 (nothing may run)", c)
		}
	})
}
