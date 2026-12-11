package storagetest

// RunOps is the shared conformance suite for the facade's engine operations:
// partitions, audit and bulk insert. It is written once and runs unchanged on
// every engine target (decision 18); the only engine-specific SQL is inside
// Target.CreateTimeTable.
//
// ASSUMPTIONS:
// - coreRow(id, ts) returns a TimeRow with SignalID "sig-1"; it is only called with untyped constant ids, so its id parameter type does not matter here.
// - The unpartitioned time table created by NewTimeTable rejects a repeated (id, ts) pair as a duplicate key.
// - The audited table is a TimeRow time table; its key column is "id" and its listed columns are "signal_id" and "val".
// - Audit rows read in audit_id order follow the order in which the audited statements ran.
// - JSON values in row_key/old_values/new_values are compared through fmt.Sprint, so a number decoded as float64 or json.Number compares by its text.
// - A NULL old_values/new_values column scans into a nil map.
// - "bad name; drop" is rejected by ValidIdentifier.
// - Tx.BulkInsert with zero rows returns (0, nil) without sending anything, so it succeeds even for a table that does not exist.
// - A row-length mismatch is rejected before anything reaches the server, so the same transaction can still insert afterwards and commit.
// - InTx returns the callback's error (possibly wrapped) so errors.Is matches it.
// - Without Partitioning the capability gate may run before the identifier check, so the partition invalid-identifier subtest is skipped there.
// - A 24h hypertable chunk covers [day, day+24h) in UTC because chunks are epoch-aligned.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

const (
	opsPartTable      = "storagetest_ops_parts"
	opsNoPartTable    = "storagetest_ops_noparts"
	opsAuditedTable   = "storagetest_ops_audited"
	opsAuditTableName = "storagetest_ops_audited_audit"
	opsBulkTable      = "storagetest_ops_bulk"
	opsMissingTable   = "storagetest_ops_missing"
	opsBadIdent       = "bad name; drop"
	opsBulkRowCount   = 25000
	opsDay            = 24 * time.Hour
)

var errOpsAbort = errors.New("storagetest: abort transaction")

// opsBulkColumns are the TimeRow columns in the order BulkInsert rows use.
var opsBulkColumns = []string{"id", "ts", "signal_id", "val"}

// AuditRow is one row of <table>_audit (decision 10) for the audited table
// RunOps uses. Later engine phases read audit rows through this model.
type AuditRow struct {
	bun.BaseModel `bun:"table:storagetest_ops_audited_audit,alias:au"`

	AuditID   int64          `bun:"audit_id,pk"`
	RowKey    map[string]any `bun:"row_key"`
	Operation string         `bun:"operation"`
	ChangedBy sql.NullString `bun:"changed_by"`
	ChangedAt time.Time      `bun:"changed_at"`
	OldValues map[string]any `bun:"old_values"`
	NewValues map[string]any `bun:"new_values"`
}

// OpsDays returns three consecutive UTC midnights used by the partition tests.
func OpsDays() []time.Time {
	base := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)
	return []time.Time{base, base.Add(opsDay), base.Add(2 * opsDay)}
}

// RequireDayPartitions fails unless parts is exactly one named partition per
// day, ordered by Start, each covering [day, day+24h) in UTC.
func RequireDayPartitions(t testing.TB, parts []storage.Partition, days []time.Time) {
	t.Helper()
	if len(parts) != len(days) {
		t.Fatalf("partitions = %+v, want exactly %d", parts, len(days))
	}
	seen := map[string]bool{}
	for i, p := range parts {
		if p.Name == "" {
			t.Errorf("partition %d has no name: %+v", i, p)
		}
		if seen[p.Name] {
			t.Errorf("partition name %q listed twice", p.Name)
		}
		seen[p.Name] = true
		if !p.Start.UTC().Equal(days[i]) {
			t.Errorf("partition %d Start = %s, want %s", i, p.Start.UTC(), days[i])
		}
		if want := days[i].Add(opsDay); !p.End.UTC().Equal(want) {
			t.Errorf("partition %d End = %s, want %s", i, p.End.UTC(), want)
		}
	}
}

// RunOps runs the engine-operation conformance suite against one target.
func RunOps(t *testing.T, tg Target) {
	t.Run("partitions", func(t *testing.T) { opsPartitions(t, tg) })
	t.Run("partitions_invalid_identifier", func(t *testing.T) { opsPartitionsInvalidIdentifier(t, tg) })
	t.Run("audit_with_user", func(t *testing.T) { opsAuditWithUser(t, tg) })
	t.Run("audit_without_user", func(t *testing.T) { opsAuditWithoutUser(t, tg) })
	t.Run("audit_invalid_identifier", func(t *testing.T) { opsAuditInvalidIdentifier(t, tg) })
	t.Run("bulk_insert", func(t *testing.T) { opsBulkInsert(t, tg) })
	t.Run("bulk_insert_zero_rows", func(t *testing.T) { opsBulkInsertZeroRows(t, tg) })
	t.Run("bulk_insert_row_length_mismatch", func(t *testing.T) { opsBulkInsertRowLength(t, tg) })
	t.Run("bulk_insert_duplicate_rolls_back", func(t *testing.T) { opsBulkInsertDuplicate(t, tg) })
	t.Run("bulk_insert_in_transaction", func(t *testing.T) { opsBulkInsertInTx(t, tg) })
	t.Run("bulk_insert_invalid_identifier", func(t *testing.T) { opsBulkInsertInvalidIdentifier(t, tg) })
}

func opsListPartitions(t testing.TB, db *storage.DB, table string) []storage.Partition {
	t.Helper()
	parts, err := db.ListPartitions(context.Background(), table)
	if err != nil {
		t.Fatalf("ListPartitions(%s): %v", table, err)
	}
	return parts
}

func opsPartitions(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	if !db.Capabilities().Partitioning {
		opsPartitionsUnavailable(t, db, tg)
		return
	}
	NewTimeTable(t, db, tg, opsPartTable, true)
	days := OpsDays()
	for _, day := range days {
		for call := 1; call <= 2; call++ {
			if err := db.EnsurePartition(ctx, opsPartTable, day, opsDay); err != nil {
				t.Fatalf("EnsurePartition(%s) call %d: %v", day.Format(time.RFC3339), call, err)
			}
		}
	}
	InsertTimeRows(t, db, opsPartTable, []TimeRow{
		coreRow(1, days[0].Add(time.Hour)),
		coreRow(2, days[1].Add(time.Hour)),
		coreRow(3, days[2].Add(time.Hour)),
	})

	parts := opsListPartitions(t, db, opsPartTable)
	RequireDayPartitions(t, parts, days)

	if err := db.DropPartition(ctx, opsPartTable, parts[0]); err != nil {
		t.Fatalf("DropPartition(%+v): %v", parts[0], err)
	}
	if n := CountTimeRowByID(t, db, opsPartTable, 1); n != 0 {
		t.Errorf("row 1 (dropped day) count = %d, want 0", n)
	}
	if n := CountTimeRowByID(t, db, opsPartTable, 2); n != 1 {
		t.Errorf("row 2 count = %d, want 1", n)
	}
	if n := CountTimeRowByID(t, db, opsPartTable, 3); n != 1 {
		t.Errorf("row 3 count = %d, want 1", n)
	}
	if n := CountAllTimeRows(t, db, opsPartTable); n != 2 {
		t.Errorf("rows after drop = %d, want 2", n)
	}
	after := opsListPartitions(t, db, opsPartTable)
	for _, p := range after {
		if p.Name == parts[0].Name {
			t.Errorf("dropped partition %q still listed", p.Name)
		}
	}
	RequireDayPartitions(t, after, days[1:])
}

func opsPartitionsUnavailable(t *testing.T, db *storage.DB, tg Target) {
	ctx := context.Background()
	NewTimeTable(t, db, tg, opsNoPartTable, false)
	day := OpsDays()[0]
	InsertTimeRows(t, db, opsNoPartTable, []TimeRow{coreRow(1, day.Add(time.Hour))})

	if _, err := db.ListPartitions(ctx, opsNoPartTable); !errors.Is(err, storage.ErrUnavailable) {
		t.Errorf("ListPartitions without Partitioning: err = %v, want ErrUnavailable", err)
	}
	if err := db.EnsurePartition(ctx, opsNoPartTable, day, opsDay); !errors.Is(err, storage.ErrUnavailable) {
		t.Errorf("EnsurePartition without Partitioning: err = %v, want ErrUnavailable", err)
	}
	p := storage.Partition{Name: opsNoPartTable, Start: day, End: day.Add(opsDay)}
	if err := db.DropPartition(ctx, opsNoPartTable, p); !errors.Is(err, storage.ErrUnavailable) {
		t.Errorf("DropPartition without Partitioning: err = %v, want ErrUnavailable", err)
	}
	if n := CountAllTimeRows(t, db, opsNoPartTable); n != 1 {
		t.Errorf("rows after unavailable partition calls = %d, want 1 (nothing changed)", n)
	}
}

func opsPartitionsInvalidIdentifier(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	if !db.Capabilities().Partitioning {
		t.Skip("target has no Partitioning; the capability gate answers first")
	}
	day := OpsDays()[0]
	_, err := db.ListPartitions(ctx, opsBadIdent)
	requireInvalidIdentifier(t, "ListPartitions table", err)
	err = db.EnsurePartition(ctx, opsBadIdent, day, opsDay)
	requireInvalidIdentifier(t, "EnsurePartition table", err)
	err = db.DropPartition(ctx, opsBadIdent, storage.Partition{Name: opsPartTable, Start: day, End: day.Add(opsDay)})
	requireInvalidIdentifier(t, "DropPartition table", err)
}

// opsAuditSpec is the audit spec RunOps enables on opsAuditedTable.
func opsAuditSpec() storage.AuditSpec {
	return storage.AuditSpec{
		Table:      opsAuditedTable,
		KeyColumns: []string{"id"},
		Columns:    []string{"signal_id", "val"},
	}
}

// opsAuditFixture creates the audited table, schedules its audit table for
// drop and enables audit twice (the second call must be a no-op).
func opsAuditFixture(t *testing.T, db *storage.DB, tg Target) {
	t.Helper()
	ctx := context.Background()
	NewTimeTable(t, db, tg, opsAuditedTable, false)
	DropTableAtCleanup(t, db, opsAuditTableName)
	for call := 1; call <= 2; call++ {
		if err := db.EnableAudit(ctx, opsAuditSpec()); err != nil {
			t.Fatalf("EnableAudit call %d: %v", call, err)
		}
	}
}

func opsTxInsert(ctx context.Context, tx *storage.Tx, table string, row TimeRow) error {
	if _, err := tx.Bun().NewInsert().Model(&row).ModelTableExpr("?", bun.Ident(table)).Exec(ctx); err != nil {
		return fmt.Errorf("insert into %s: %w", table, err)
	}
	return nil
}

func opsReadAudit(t testing.TB, db *storage.DB) []AuditRow {
	t.Helper()
	var rows []AuditRow
	if err := db.Bun().NewSelect().Model(&rows).Order("audit_id").Scan(context.Background()); err != nil {
		t.Fatalf("read %s: %v", opsAuditTableName, err)
	}
	return rows
}

// opsAuditWant is the expected content of one audit row; an empty user means
// changed_by is NULL and a nil map means the JSON column is NULL.
type opsAuditWant struct {
	op        string
	user      string
	key       map[string]string
	oldValues map[string]string
	newValues map[string]string
}

func opsRequireJSON(t testing.TB, what string, got map[string]any, want map[string]string) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s = %v, want NULL", what, got)
		}
		return
	}
	if len(got) != len(want) {
		t.Errorf("%s = %v, want exactly the keys of %v", what, got, want)
		return
	}
	for k, w := range want {
		v, ok := got[k]
		if !ok {
			t.Errorf("%s = %v, missing key %q", what, got, k)
			continue
		}
		if s := fmt.Sprint(v); s != w {
			t.Errorf("%s[%q] = %s, want %s", what, k, s, w)
		}
	}
}

func opsRequireAudit(t testing.TB, rows []AuditRow, want []opsAuditWant) {
	t.Helper()
	if len(rows) != len(want) {
		t.Fatalf("audit rows = %+v, want exactly %d", rows, len(want))
	}
	for i, w := range want {
		got := rows[i]
		what := fmt.Sprintf("audit row %d", i)
		if got.Operation != w.op {
			t.Errorf("%s operation = %q, want %q", what, got.Operation, w.op)
		}
		switch {
		case w.user == "" && got.ChangedBy.Valid:
			t.Errorf("%s changed_by = %q, want NULL", what, got.ChangedBy.String)
		case w.user != "" && (!got.ChangedBy.Valid || got.ChangedBy.String != w.user):
			t.Errorf("%s changed_by = %+v, want %q", what, got.ChangedBy, w.user)
		}
		if got.ChangedAt.IsZero() {
			t.Errorf("%s changed_at is zero", what)
		}
		opsRequireJSON(t, what+" row_key", got.RowKey, w.key)
		opsRequireJSON(t, what+" old_values", got.OldValues, w.oldValues)
		opsRequireJSON(t, what+" new_values", got.NewValues, w.newValues)
	}
}

func opsAuditWithUser(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	opsAuditFixture(t, db, tg)
	row := coreRow(1, OpsDays()[0].Add(time.Hour))
	row.Val = 5

	err := db.InTx(ctx, storage.TxOptions{User: "bob"}, func(tx *storage.Tx) error {
		if err := opsTxInsert(ctx, tx, opsAuditedTable, row); err != nil {
			return err
		}
		if _, err := tx.Bun().NewUpdate().Model(&row).ModelTableExpr("?", bun.Ident(opsAuditedTable)).
			Set("? = ?", bun.Ident("val"), 42).Where("? = ?", bun.Ident("id"), row.ID).Exec(ctx); err != nil {
			return fmt.Errorf("update: %w", err)
		}
		if _, err := tx.Bun().NewDelete().Model(&row).ModelTableExpr("?", bun.Ident(opsAuditedTable)).
			Where("? = ?", bun.Ident("id"), row.ID).Exec(ctx); err != nil {
			return fmt.Errorf("delete: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("InTx(bob): %v", err)
	}

	key := map[string]string{"id": "1"}
	opsRequireAudit(t, opsReadAudit(t, db), []opsAuditWant{
		{op: "INSERT", user: "bob", key: key, newValues: map[string]string{"signal_id": "sig-1", "val": "5"}},
		{
			op: "UPDATE", user: "bob", key: key,
			oldValues: map[string]string{"signal_id": "sig-1", "val": "5"},
			newValues: map[string]string{"signal_id": "sig-1", "val": "42"},
		},
		{op: "DELETE", user: "bob", key: key, oldValues: map[string]string{"signal_id": "sig-1", "val": "42"}},
	})
}

func opsAuditWithoutUser(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	opsAuditFixture(t, db, tg)
	ts := OpsDays()[0].Add(time.Hour)

	first := coreRow(1, ts)
	first.Val = 11
	err := db.InTx(ctx, storage.TxOptions{User: "bob"}, func(tx *storage.Tx) error {
		return opsTxInsert(ctx, tx, opsAuditedTable, first)
	})
	if err != nil {
		t.Fatalf("InTx(bob): %v", err)
	}

	second := coreRow(2, ts)
	second.Val = 12
	InsertTimeRows(t, db, opsAuditedTable, []TimeRow{second})

	third := coreRow(3, ts)
	third.Val = 13
	err = db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
		return opsTxInsert(ctx, tx, opsAuditedTable, third)
	})
	if err != nil {
		t.Fatalf("InTx(no user): %v", err)
	}

	opsRequireAudit(t, opsReadAudit(t, db), []opsAuditWant{
		{op: "INSERT", user: "bob", key: map[string]string{"id": "1"}, newValues: map[string]string{"signal_id": "sig-1", "val": "11"}},
		{op: "INSERT", key: map[string]string{"id": "2"}, newValues: map[string]string{"signal_id": "sig-1", "val": "12"}},
		{op: "INSERT", key: map[string]string{"id": "3"}, newValues: map[string]string{"signal_id": "sig-1", "val": "13"}},
	})
}

func opsAuditInvalidIdentifier(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)

	spec := opsAuditSpec()
	spec.Table = opsBadIdent
	requireInvalidIdentifier(t, "EnableAudit table", db.EnableAudit(ctx, spec))

	spec = opsAuditSpec()
	spec.KeyColumns = []string{opsBadIdent}
	requireInvalidIdentifier(t, "EnableAudit key column", db.EnableAudit(ctx, spec))

	spec = opsAuditSpec()
	spec.Columns = []string{"signal_id", opsBadIdent}
	requireInvalidIdentifier(t, "EnableAudit column", db.EnableAudit(ctx, spec))
}

// opsBulkRows builds count TimeRow-shaped bulk rows with ids first..first+count-1,
// one second apart from the first partition day.
func opsBulkRows(first int64, count int) [][]any {
	base := OpsDays()[0]
	rows := make([][]any, 0, count)
	for i := 0; i < count; i++ {
		id := first + int64(i)
		rows = append(rows, []any{id, base.Add(time.Duration(i) * time.Second), "sig-1", id})
	}
	return rows
}

func opsBulkInsert(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	NewTimeTable(t, db, tg, opsBulkTable, false)

	var n int64
	err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
		var err error
		n, err = tx.BulkInsert(ctx, opsBulkTable, opsBulkColumns, opsBulkRows(1, opsBulkRowCount))
		return err
	})
	if err != nil {
		t.Fatalf("BulkInsert(%d rows): %v", opsBulkRowCount, err)
	}
	if n != opsBulkRowCount {
		t.Errorf("BulkInsert returned %d, want %d", n, opsBulkRowCount)
	}
	if got := CountAllTimeRows(t, db, opsBulkTable); got != opsBulkRowCount {
		t.Errorf("rows after BulkInsert = %d, want %d", got, opsBulkRowCount)
	}
	if got := CountTimeRowByID(t, db, opsBulkTable, opsBulkRowCount); got != 1 {
		t.Errorf("last bulk row count = %d, want 1", got)
	}
}

func opsBulkInsertZeroRows(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	NewTimeTable(t, db, tg, opsBulkTable, false)

	cases := []struct {
		name  string
		table string
		rows  [][]any
	}{
		{name: "nil rows", table: opsBulkTable, rows: nil},
		{name: "empty rows", table: opsBulkTable, rows: [][]any{}},
		{name: "missing table proves nothing runs", table: opsMissingTable, rows: [][]any{}},
	}
	for _, tc := range cases {
		err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
			n, err := tx.BulkInsert(ctx, tc.table, opsBulkColumns, tc.rows)
			if err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("%s: BulkInsert returned %d, want 0", tc.name, n)
			}
			return nil
		})
		if err != nil {
			t.Errorf("%s: BulkInsert(0 rows): %v", tc.name, err)
		}
	}
	if got := CountAllTimeRows(t, db, opsBulkTable); got != 0 {
		t.Errorf("rows after empty BulkInsert = %d, want 0", got)
	}
}

func opsBulkInsertRowLength(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	NewTimeTable(t, db, tg, opsBulkTable, false)
	ts := OpsDays()[0]

	cases := []struct {
		name string
		id   int64
		bad  []any
	}{
		{name: "short row", id: 10, bad: []any{int64(2), ts}},
		{name: "long row", id: 11, bad: []any{int64(3), ts, "sig-1", int64(3), "extra"}},
	}
	for _, tc := range cases {
		err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
			rows := [][]any{{int64(1), ts, "sig-1", int64(1)}, tc.bad}
			n, err := tx.BulkInsert(ctx, opsBulkTable, opsBulkColumns, rows)
			if err == nil {
				t.Errorf("%s: BulkInsert accepted a row whose length differs from columns", tc.name)
			}
			if n != 0 {
				t.Errorf("%s: BulkInsert returned %d on a rejected batch, want 0", tc.name, n)
			}
			if _, err := tx.BulkInsert(ctx, opsBulkTable, opsBulkColumns, opsBulkRows(tc.id, 1)); err != nil {
				return fmt.Errorf("insert after rejected batch (was it sent?): %w", err)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	if got := CountTimeRowByID(t, db, opsBulkTable, 1); got != 0 {
		t.Errorf("row 1 of a rejected batch count = %d, want 0", got)
	}
	if got := CountAllTimeRows(t, db, opsBulkTable); got != 2 {
		t.Errorf("rows after rejected batches = %d, want 2 (only the follow-up rows)", got)
	}
}

func opsBulkInsertDuplicate(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	NewTimeTable(t, db, tg, opsBulkTable, false)
	existing := coreRow(1, OpsDays()[0])
	InsertTimeRows(t, db, opsBulkTable, []TimeRow{existing})

	err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
		if _, err := tx.BulkInsert(ctx, opsBulkTable, opsBulkColumns, opsBulkRows(100, 5)); err != nil {
			return fmt.Errorf("first bulk insert: %w", err)
		}
		rows := append(opsBulkRows(2, 9), []any{existing.ID, existing.TS, existing.SignalID, existing.Val})
		_, err := tx.BulkInsert(ctx, opsBulkTable, opsBulkColumns, rows)
		return err
	})
	if err == nil {
		t.Fatal("BulkInsert with a duplicate key returned nil")
	}
	if got := CountAllTimeRows(t, db, opsBulkTable); got != 1 {
		t.Errorf("rows after failed transaction = %d, want 1 (only the pre-existing row)", got)
	}
	if got := CountTimeRowByID(t, db, opsBulkTable, 2); got != 0 {
		t.Errorf("row 2 from the failing batch count = %d, want 0", got)
	}
	if got := CountTimeRowByID(t, db, opsBulkTable, 100); got != 0 {
		t.Errorf("row 100 from the earlier batch in the same transaction count = %d, want 0", got)
	}
}

func opsBulkInsertInTx(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	NewTimeTable(t, db, tg, opsBulkTable, false)

	err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
		n, err := tx.BulkInsert(ctx, opsBulkTable, opsBulkColumns, opsBulkRows(200, 10))
		if err != nil {
			return fmt.Errorf("bulk insert: %w", err)
		}
		if n != 10 {
			t.Errorf("BulkInsert returned %d, want 10", n)
		}
		return errOpsAbort
	})
	if !errors.Is(err, errOpsAbort) {
		t.Fatalf("InTx err = %v, want the callback's abort error", err)
	}
	if got := CountAllTimeRows(t, db, opsBulkTable); got != 0 {
		t.Errorf("rows after rolled-back transaction = %d, want 0", got)
	}
}

func opsBulkInsertInvalidIdentifier(t *testing.T, tg Target) {
	ctx := context.Background()
	db := OpenTarget(t, tg.Config)
	rows := opsBulkRows(1, 1)
	err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
		_, err := tx.BulkInsert(ctx, opsBadIdent, opsBulkColumns, rows)
		requireInvalidIdentifier(t, "BulkInsert table", err)
		_, err = tx.BulkInsert(ctx, opsBulkTable, []string{"id", "ts", "signal_id", opsBadIdent}, rows)
		requireInvalidIdentifier(t, "BulkInsert column", err)
		return nil
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}
}
