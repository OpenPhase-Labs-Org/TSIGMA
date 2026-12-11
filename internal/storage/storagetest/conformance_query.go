// conformance_query.go holds the shared query conformance suite (RunQueries)
// and the QueryRow model and helpers it is built from. It runs unchanged on
// every configuration: every query is built with Bun through the facade.

package storagetest

// ASSUMPTIONS:
// - OpenTarget(t, cfg) accepts a *testing.T and the Target's Config, opens the DB and closes it at cleanup.
// - Target.Config is the storage.Config passed to OpenTarget; RunQueries ignores Target.CreateTimeTable.
// - (*storage.Tx).Upsert(ctx, model, key...) takes a pointer to one model or a pointer to a slice of models.
// - A failed Upsert inside InTx that "runs nothing" leaves the transaction usable, so returning nil commits cleanly.
// - Upsert of a non-pointer model returns an error and runs nothing (grounding brief: pointer checks before table lookup).
// - Upsert on key "id" (the primary key) is the only live key used: the table has no other unique constraint.
// - Fixture instants are exact to the microsecond so no engine rounding can differ from Truncate.
// - Meta numbers are written as Go ints and read back as float64 (encoding/json default, no json_use_number).
// - The table is dropped before it is created so a leftover table from a crashed run cannot skew counts.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// QueryRow is the Bun model behind the query conformance suite. It carries no
// engine-specific type: tag; the engine's Bun dialect maps every Go type.
type QueryRow struct {
	bun.BaseModel `bun:"table:storagetest_query,alias:q"`

	ID       int64          `bun:"id,pk"`
	SignalID string         `bun:"signal_id,notnull"`
	TS       time.Time      `bun:"ts,notnull"`
	Val      int64          `bun:"val,notnull"`
	Ratio    float64        `bun:"ratio,notnull"`
	Note     *string        `bun:"note"`
	Enabled  bool           `bun:"enabled,notnull"`
	Meta     map[string]any `bun:"meta"`
}

// Injection values the suite writes and reads back byte-for-byte.
const (
	QueryInjectionDrop   = "x'); DROP TABLE storagetest_query; --"
	QueryInjectionQuotes = `O'Brien "quoted" \ back`
)

// QueryInjectionValues returns every injection value the suite exercises.
func QueryInjectionValues() []string {
	return []string{QueryInjectionDrop, QueryInjectionQuotes}
}

// queryBaseTS is microsecond-exact so no engine rounding can differ from truncation.
var queryBaseTS = time.Date(2026, time.March, 14, 15, 9, 26, 535897000, time.UTC)

// QueryRowFixture builds a deterministic row. Even ids carry a non-nil Note and
// Enabled=false; odd ids carry a nil Note and Enabled=true. Meta holds a nested
// object, an array, a string and a number, with numbers written as Go ints.
func QueryRowFixture(id int64, signalID string) QueryRow {
	var note *string
	if id%2 == 0 {
		n := fmt.Sprintf("note-%d", id)
		note = &n
	}
	return QueryRow{
		ID:       id,
		SignalID: signalID,
		TS:       queryBaseTS.Add(time.Duration(id) * time.Minute),
		Val:      id * 10,
		Ratio:    float64(id) + 0.25,
		Note:     note,
		Enabled:  id%2 == 1,
		Meta: map[string]any{
			"num": id,
			"obj": map[string]any{"k": "v", "n": 2},
			"arr": []any{"a", 1, true},
			"str": signalID,
		},
	}
}

// QueryMetaWant is the Meta of QueryRowFixture(id, signalID) as it must read
// back: every number a float64.
func QueryMetaWant(id int64, signalID string) map[string]any {
	return map[string]any{
		"num": float64(id),
		"obj": map[string]any{"k": "v", "n": float64(2)},
		"arr": []any{"a", float64(1), true},
		"str": signalID,
	}
}

// NewQueryTable drops any leftover storagetest_query table, creates it from
// the QueryRow model and drops it again at cleanup.
func NewQueryTable(t *testing.T, db *storage.DB) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Bun().NewDropTable().Model((*QueryRow)(nil)).IfExists().Exec(ctx); err != nil {
		t.Fatalf("drop leftover query table: %v", err)
	}
	if _, err := db.Bun().NewCreateTable().Model((*QueryRow)(nil)).IfNotExists().Exec(ctx); err != nil {
		t.Fatalf("create query table: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.Bun().NewDropTable().Model((*QueryRow)(nil)).IfExists().Exec(context.Background()); err != nil {
			t.Errorf("drop query table: %v", err)
		}
	})
}

// InsertQueryRow inserts one row through idb.
func InsertQueryRow(t *testing.T, idb bun.IDB, row QueryRow) {
	t.Helper()
	if _, err := idb.NewInsert().Model(&row).Exec(context.Background()); err != nil {
		t.Fatalf("insert query row %d: %v", row.ID, err)
	}
}

// InsertQueryRows inserts a slice of rows in one statement through idb.
func InsertQueryRows(t *testing.T, idb bun.IDB, rows []QueryRow) {
	t.Helper()
	if _, err := idb.NewInsert().Model(&rows).Exec(context.Background()); err != nil {
		t.Fatalf("insert %d query rows: %v", len(rows), err)
	}
}

// GetQueryRow selects one row by primary key through idb.
func GetQueryRow(t *testing.T, idb bun.IDB, id int64) QueryRow {
	t.Helper()
	got := QueryRow{ID: id}
	if err := idb.NewSelect().Model(&got).WherePK().Scan(context.Background()); err != nil {
		t.Fatalf("select query row %d: %v", id, err)
	}
	return got
}

// CountQueryRows counts the rows whose signal_id equals signalID.
func CountQueryRows(t *testing.T, idb bun.IDB, signalID string) int64 {
	t.Helper()
	n, err := idb.NewSelect().Model((*QueryRow)(nil)).Where("? = ?", bun.Ident("signal_id"), signalID).Count(context.Background())
	if err != nil {
		t.Fatalf("count query rows for %q: %v", signalID, err)
	}
	return n
}

// CountAllQueryRows counts every row; it fails the test if the table is gone.
func CountAllQueryRows(t *testing.T, idb bun.IDB) int64 {
	t.Helper()
	n, err := idb.NewSelect().Model((*QueryRow)(nil)).Count(context.Background())
	if err != nil {
		t.Fatalf("count all query rows: %v", err)
	}
	return n
}

// queryNormalizeMeta turns a written Meta into what must read back: the
// encoding/json view of it, so every number is a float64.
func queryNormalizeMeta(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal meta: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal meta: %v", err)
	}
	return out
}

// AssertQueryRowEqual checks that got holds every field of want: TS as the
// same UTC instant to the microsecond, Note by nil-ness and value, and Meta
// as its JSON view (numbers as float64).
func AssertQueryRowEqual(t *testing.T, got, want QueryRow) {
	t.Helper()
	if got.ID != want.ID {
		t.Errorf("ID = %d, want %d", got.ID, want.ID)
	}
	if got.SignalID != want.SignalID {
		t.Errorf("row %d SignalID = %q, want %q", want.ID, got.SignalID, want.SignalID)
	}
	gotTS := got.TS.UTC().Truncate(time.Microsecond)
	wantTS := want.TS.UTC().Truncate(time.Microsecond)
	if !gotTS.Equal(wantTS) {
		t.Errorf("row %d TS = %s, want %s", want.ID, gotTS.Format(time.RFC3339Nano), wantTS.Format(time.RFC3339Nano))
	}
	if got.Val != want.Val {
		t.Errorf("row %d Val = %d, want %d", want.ID, got.Val, want.Val)
	}
	if got.Ratio != want.Ratio {
		t.Errorf("row %d Ratio = %v, want %v", want.ID, got.Ratio, want.Ratio)
	}
	switch {
	case want.Note == nil && got.Note != nil:
		t.Errorf("row %d Note = %q, want nil", want.ID, *got.Note)
	case want.Note != nil && got.Note == nil:
		t.Errorf("row %d Note = nil, want %q", want.ID, *want.Note)
	case want.Note != nil && *got.Note != *want.Note:
		t.Errorf("row %d Note = %q, want %q", want.ID, *got.Note, *want.Note)
	}
	if got.Enabled != want.Enabled {
		t.Errorf("row %d Enabled = %v, want %v", want.ID, got.Enabled, want.Enabled)
	}
	if wantMeta := queryNormalizeMeta(t, want.Meta); !reflect.DeepEqual(got.Meta, wantMeta) {
		t.Errorf("row %d Meta = %#v, want %#v", want.ID, got.Meta, wantMeta)
	}
}

// queryInTx runs fn in a transaction and fails the test if InTx errors.
func queryInTx(t *testing.T, db *storage.DB, fn func(tx *storage.Tx) error) {
	t.Helper()
	if err := db.InTx(context.Background(), storage.TxOptions{}, fn); err != nil {
		t.Fatalf("InTx: %v", err)
	}
}

// queryChangedRow differs from QueryRowFixture(id, ...) in every non-key column.
func queryChangedRow(id int64, signalID string) QueryRow {
	base := QueryRowFixture(id, signalID+"-old")
	changed := QueryRow{
		ID:       id,
		SignalID: signalID,
		TS:       queryBaseTS.Add(48*time.Hour + time.Duration(id)*time.Second),
		Val:      -5 - id,
		Ratio:    9.75 + float64(id),
		Enabled:  !base.Enabled,
		Meta: map[string]any{
			"num": id + 1000,
			"obj": map[string]any{"changed": true},
			"arr": []any{"z"},
			"str": "changed",
		},
	}
	if base.Note == nil {
		n := fmt.Sprintf("changed-%d", id)
		changed.Note = &n
	}
	return changed
}

// RunQueries runs the query conformance suite against tg. Every query goes
// through (*DB).Bun() or (*Tx).Bun(), plus (*Tx).Upsert.
func RunQueries(t *testing.T, tg Target) {
	t.Helper()
	ctx := context.Background()

	t.Run("insert_one_select_by_pk_round_trips_every_field", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		withNote := QueryRowFixture(2, "sig-a")
		noNote := QueryRowFixture(3, "sig-a")
		if withNote.Note == nil || withNote.Enabled || noNote.Note != nil || !noNote.Enabled {
			t.Fatalf("fixture must cover Note nil/non-nil and Enabled true/false")
		}
		InsertQueryRow(t, db.Bun(), withNote)
		InsertQueryRow(t, db.Bun(), noNote)
		for _, want := range []QueryRow{withNote, noNote} {
			got := GetQueryRow(t, db.Bun(), want.ID)
			AssertQueryRowEqual(t, got, want)
			if wantMeta := QueryMetaWant(want.ID, want.SignalID); !reflect.DeepEqual(got.Meta, wantMeta) {
				t.Errorf("row %d Meta = %#v, want %#v", want.ID, got.Meta, wantMeta)
			}
			if _, ok := got.Meta["num"].(float64); !ok {
				t.Errorf("row %d Meta[num] is %T, want float64", want.ID, got.Meta["num"])
			}
			if _, ok := got.Meta["obj"].(map[string]any); !ok {
				t.Errorf("row %d Meta[obj] is %T, want map[string]any", want.ID, got.Meta["obj"])
			}
			if _, ok := got.Meta["arr"].([]any); !ok {
				t.Errorf("row %d Meta[arr] is %T, want []any", want.ID, got.Meta["arr"])
			}
			if _, ok := got.Meta["str"].(string); !ok {
				t.Errorf("row %d Meta[str] is %T, want string", want.ID, got.Meta["str"])
			}
		}
	})

	t.Run("insert_slice_of_500", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		rows := make([]QueryRow, 0, 500)
		for id := int64(1); id <= 500; id++ {
			rows = append(rows, QueryRowFixture(id, "bulk"))
		}
		InsertQueryRows(t, db.Bun(), rows)
		if n := CountQueryRows(t, db.Bun(), "bulk"); n != 500 {
			t.Fatalf("count bulk = %d, want 500", n)
		}
		if n := CountAllQueryRows(t, db.Bun()); n != 500 {
			t.Fatalf("count all = %d, want 500", n)
		}
		for _, id := range []int64{1, 250, 500} {
			AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), id), QueryRowFixture(id, "bulk"))
		}
	})

	t.Run("where_order_limit_offset_returns_page_two_of_three", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		var rows []QueryRow
		for id := int64(109); id >= 101; id-- {
			rows = append(rows, QueryRowFixture(id, "page"))
		}
		for id := int64(201); id <= 203; id++ {
			rows = append(rows, QueryRowFixture(id, "other"))
		}
		InsertQueryRows(t, db.Bun(), rows)
		var got []QueryRow
		err := db.Bun().NewSelect().Model(&got).
			Where("? = ?", bun.Ident("signal_id"), "page").
			OrderExpr("? ASC", bun.Ident("id")).
			Limit(3).
			Offset(3).
			Scan(ctx)
		if err != nil {
			t.Fatalf("select page: %v", err)
		}
		wantIDs := []int64{104, 105, 106}
		if len(got) != len(wantIDs) {
			t.Fatalf("page has %d rows, want %d", len(got), len(wantIDs))
		}
		for i, id := range wantIDs {
			AssertQueryRowEqual(t, got[i], QueryRowFixture(id, "page"))
		}
	})

	t.Run("count_with_where", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		var rows []QueryRow
		for id := int64(1); id <= 7; id++ {
			rows = append(rows, QueryRowFixture(id, "count-a"))
		}
		for id := int64(8); id <= 11; id++ {
			rows = append(rows, QueryRowFixture(id, "count-b"))
		}
		InsertQueryRows(t, db.Bun(), rows)
		if n := CountQueryRows(t, db.Bun(), "count-a"); n != 7 {
			t.Errorf("count count-a = %d, want 7", n)
		}
		n, err := db.Bun().NewSelect().Model((*QueryRow)(nil)).Where("? > ?", bun.Ident("val"), 50).Count(ctx)
		if err != nil {
			t.Fatalf("count val > 50: %v", err)
		}
		if n != 6 {
			t.Errorf("count val > 50 = %d, want 6", n)
		}
		n, err = db.Bun().NewSelect().Model((*QueryRow)(nil)).Where("? = ?", bun.Ident("signal_id"), "none").Count(ctx)
		if err != nil {
			t.Fatalf("count none: %v", err)
		}
		if n != 0 {
			t.Errorf("count none = %d, want 0", n)
		}
	})

	t.Run("update_one_column_by_pk", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		InsertQueryRows(t, db.Bun(), []QueryRow{QueryRowFixture(1, "upd"), QueryRowFixture(2, "upd")})
		row := GetQueryRow(t, db.Bun(), 1)
		row.Val = 999
		row.SignalID = "must-not-be-written"
		res, err := db.Bun().NewUpdate().Model(&row).Column("val").WherePK().Exec(ctx)
		if err != nil {
			t.Fatalf("update val: %v", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("update RowsAffected = %d, %v; want 1, nil", n, err)
		}
		want := QueryRowFixture(1, "upd")
		want.Val = 999
		AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 1), want)
		AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 2), QueryRowFixture(2, "upd"))
	})

	t.Run("delete_by_where", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		var rows []QueryRow
		for id := int64(1); id <= 5; id++ {
			rows = append(rows, QueryRowFixture(id, "del"))
		}
		for id := int64(6); id <= 8; id++ {
			rows = append(rows, QueryRowFixture(id, "keep"))
		}
		InsertQueryRows(t, db.Bun(), rows)
		res, err := db.Bun().NewDelete().Model((*QueryRow)(nil)).Where("? = ?", bun.Ident("signal_id"), "del").Exec(ctx)
		if err != nil {
			t.Fatalf("delete: %v", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 5 {
			t.Fatalf("delete RowsAffected = %d, %v; want 5, nil", n, err)
		}
		if n := CountQueryRows(t, db.Bun(), "del"); n != 0 {
			t.Errorf("count del = %d, want 0", n)
		}
		if n := CountQueryRows(t, db.Bun(), "keep"); n != 3 {
			t.Errorf("count keep = %d, want 3", n)
		}
	})

	t.Run("tx_bun_query_inside_rolled_back_intx_leaves_nothing", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		InsertQueryRow(t, db.Bun(), QueryRowFixture(1, "tx"))
		sentinel := errors.New("storagetest: roll back query tx")
		err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
			InsertQueryRow(t, tx.Bun(), QueryRowFixture(2, "tx"))
			if n := CountQueryRows(t, tx.Bun(), "tx"); n != 2 {
				t.Errorf("count inside tx = %d, want 2", n)
			}
			row := QueryRowFixture(1, "tx")
			row.Val = 12345
			if _, err := tx.Bun().NewUpdate().Model(&row).Column("val").WherePK().Exec(ctx); err != nil {
				t.Errorf("update inside tx: %v", err)
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("InTx error = %v, want it to wrap the sentinel", err)
		}
		if n := CountAllQueryRows(t, db.Bun()); n != 1 {
			t.Fatalf("count after rollback = %d, want 1", n)
		}
		AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 1), QueryRowFixture(1, "tx"))
	})

	t.Run("injection_values_round_trip_and_table_survives", func(t *testing.T) {
		for i, v := range QueryInjectionValues() {
			t.Run(fmt.Sprintf("value_%d", i), func(t *testing.T) {
				db := OpenTarget(t, tg.Config)
				NewQueryTable(t, db)
				InsertQueryRows(t, db.Bun(), []QueryRow{QueryRowFixture(1, "plain"), QueryRowFixture(11, "before")})

				inserted := QueryRowFixture(10, v)
				inserted.Meta = map[string]any{"s": v}
				InsertQueryRow(t, db.Bun(), inserted)

				updated := QueryRowFixture(11, v)
				updated.Meta = map[string]any{"s": v}
				if _, err := db.Bun().NewUpdate().Model(&updated).Column("signal_id", "meta").WherePK().Exec(ctx); err != nil {
					t.Fatalf("update with injection value: %v", err)
				}

				upsertNew := QueryRowFixture(12, v)
				upsertNew.Meta = map[string]any{"s": v}
				upsertExisting := QueryRowFixture(1, v)
				upsertExisting.Meta = map[string]any{"s": v}
				queryInTx(t, db, func(tx *storage.Tx) error {
					if err := tx.Upsert(ctx, &upsertNew, "id"); err != nil {
						return err
					}
					return tx.Upsert(ctx, &upsertExisting, "id")
				})

				if n := CountAllQueryRows(t, db.Bun()); n != 4 {
					t.Fatalf("count all = %d, want 4 (table must survive, count unchanged)", n)
				}
				var got []QueryRow
				err := db.Bun().NewSelect().Model(&got).
					Where("? = ?", bun.Ident("signal_id"), v).
					OrderExpr("? ASC", bun.Ident("id")).
					Scan(ctx)
				if err != nil {
					t.Fatalf("select by injection value: %v", err)
				}
				wantRows := []QueryRow{upsertExisting, inserted, updated, upsertNew}
				if len(got) != len(wantRows) {
					t.Fatalf("select by injection value returned %d rows, want %d", len(got), len(wantRows))
				}
				for j, want := range wantRows {
					if got[j].SignalID != v {
						t.Errorf("row %d SignalID = %q, want %q byte-for-byte", got[j].ID, got[j].SignalID, v)
					}
					if s, ok := got[j].Meta["s"].(string); !ok || s != v {
						t.Errorf("row %d Meta[s] = %#v, want %q byte-for-byte", got[j].ID, got[j].Meta["s"], v)
					}
					AssertQueryRowEqual(t, got[j], want)
				}
				if n := CountQueryRows(t, db.Bun(), v); n != 4 {
					t.Errorf("count by injection value = %d, want 4", n)
				}
			})
		}
	})

	t.Run("upsert_one_inserts_new_key", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		InsertQueryRow(t, db.Bun(), QueryRowFixture(1, "ups"))
		row := QueryRowFixture(2, "ups")
		queryInTx(t, db, func(tx *storage.Tx) error {
			return tx.Upsert(ctx, &row, "id")
		})
		if n := CountAllQueryRows(t, db.Bun()); n != 2 {
			t.Fatalf("count all = %d, want 2", n)
		}
		AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 2), QueryRowFixture(2, "ups"))
		AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 1), QueryRowFixture(1, "ups"))
	})

	t.Run("upsert_one_updates_every_non_key_column", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		InsertQueryRows(t, db.Bun(), []QueryRow{QueryRowFixture(2, "ups-old"), QueryRowFixture(3, "ups-old")})
		for _, id := range []int64{2, 3} {
			changed := queryChangedRow(id, "ups-new")
			queryInTx(t, db, func(tx *storage.Tx) error {
				return tx.Upsert(ctx, &changed, "id")
			})
			AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), id), queryChangedRow(id, "ups-new"))
		}
		if n := CountAllQueryRows(t, db.Bun()); n != 2 {
			t.Fatalf("count all = %d, want 2", n)
		}
	})

	t.Run("upsert_slice_inserts_new_and_updates_existing", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		InsertQueryRows(t, db.Bun(), []QueryRow{QueryRowFixture(1, "ups"), QueryRowFixture(2, "ups")})
		rows := []QueryRow{queryChangedRow(2, "ups-new"), QueryRowFixture(3, "ups"), QueryRowFixture(4, "ups")}
		queryInTx(t, db, func(tx *storage.Tx) error {
			return tx.Upsert(ctx, &rows, "id")
		})
		if n := CountAllQueryRows(t, db.Bun()); n != 4 {
			t.Fatalf("count all = %d, want 4", n)
		}
		AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 1), QueryRowFixture(1, "ups"))
		AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 2), queryChangedRow(2, "ups-new"))
		AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 3), QueryRowFixture(3, "ups"))
		AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 4), QueryRowFixture(4, "ups"))
	})

	badKeys := []struct {
		name string
		key  []string
	}{
		{name: "empty_key", key: nil},
		{name: "key_names_no_column", key: []string{"no_such_column"}},
		{name: "one_of_keys_names_no_column", key: []string{"id", "no_such_column"}},
	}
	for _, bk := range badKeys {
		t.Run("upsert_"+bk.name+"_errors_and_runs_nothing", func(t *testing.T) {
			db := OpenTarget(t, tg.Config)
			NewQueryTable(t, db)
			InsertQueryRow(t, db.Bun(), QueryRowFixture(1, "ups"))
			existing := queryChangedRow(1, "ups-new")
			fresh := QueryRowFixture(2, "ups")
			slice := []QueryRow{queryChangedRow(1, "ups-new"), QueryRowFixture(3, "ups")}
			queryInTx(t, db, func(tx *storage.Tx) error {
				if err := tx.Upsert(ctx, &existing, bk.key...); err == nil {
					t.Errorf("Upsert(existing, %v) = nil, want error", bk.key)
				}
				if err := tx.Upsert(ctx, &fresh, bk.key...); err == nil {
					t.Errorf("Upsert(fresh, %v) = nil, want error", bk.key)
				}
				if err := tx.Upsert(ctx, &slice, bk.key...); err == nil {
					t.Errorf("Upsert(slice, %v) = nil, want error", bk.key)
				}
				return nil
			})
			if n := CountAllQueryRows(t, db.Bun()); n != 1 {
				t.Fatalf("count all = %d, want 1", n)
			}
			AssertQueryRowEqual(t, GetQueryRow(t, db.Bun(), 1), QueryRowFixture(1, "ups"))
		})
	}

	t.Run("upsert_non_pointer_model_errors_and_runs_nothing", func(t *testing.T) {
		db := OpenTarget(t, tg.Config)
		NewQueryTable(t, db)
		row := QueryRowFixture(1, "ups")
		queryInTx(t, db, func(tx *storage.Tx) error {
			if err := tx.Upsert(ctx, row, "id"); err == nil {
				t.Errorf("Upsert(non-pointer) = nil, want error")
			}
			return nil
		})
		if n := CountAllQueryRows(t, db.Bun()); n != 0 {
			t.Fatalf("count all = %d, want 0", n)
		}
	})
}
