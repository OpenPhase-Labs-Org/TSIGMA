// ASSUMPTIONS:
// - txOpenFake (tx_test.go) opens the facade over a fresh fake registered for PostgreSQL.
// - storage.ValidIdentifier rejects a table name containing a space and semicolon ("t; drop") and a column name containing a space ("a b").
// - (*storagetest.Fake).BulkInsertConnInTx() returns nil or an empty slice when BulkInsert was never called.
// - The fake's BulkInsert returns len(rows) as the inserted count.
package storage_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

func TestTxBulkInsertPassesTransactionConnection(t *testing.T) {
	cases := []struct {
		name string
		opts storage.TxOptions
	}{
		{name: "no user", opts: storage.TxOptions{}},
		{name: "with user", opts: storage.TxOptions{User: "u"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, f, _ := txOpenFake(t)
			ctx := context.Background()
			var n int64
			var bulkErr error
			err := db.InTx(ctx, tc.opts, func(tx *storage.Tx) error {
				n, bulkErr = tx.BulkInsert(ctx, "t", []string{"a", "b"}, [][]any{{1, 2}, {3, 4}})
				return bulkErr
			})
			if err != nil {
				t.Fatalf("InTx: %v", err)
			}
			if bulkErr != nil {
				t.Fatalf("BulkInsert: %v", bulkErr)
			}
			if n != 2 {
				t.Fatalf("BulkInsert returned %d, want 2", n)
			}
			got := f.BulkInsertConnInTx()
			want := []bool{true}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("BulkInsertConnInTx() = %v, want %v", got, want)
			}
		})
	}
}

func TestTxBulkInsertZeroRowsSkipsDriver(t *testing.T) {
	db, f, _ := txOpenFake(t)
	ctx := context.Background()
	var n int64 = -1
	var bulkErr error
	err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
		n, bulkErr = tx.BulkInsert(ctx, "t", []string{"a", "b"}, [][]any{})
		return bulkErr
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}
	if bulkErr != nil {
		t.Fatalf("BulkInsert: %v", bulkErr)
	}
	if n != 0 {
		t.Fatalf("BulkInsert returned %d, want 0", n)
	}
	if got := f.BulkInsertConnInTx(); len(got) != 0 {
		t.Fatalf("driver called for zero rows: BulkInsertConnInTx() = %v", got)
	}
}

func TestTxBulkInsertInvalidIdentifierSkipsDriver(t *testing.T) {
	cases := []struct {
		name    string
		table   string
		columns []string
	}{
		{name: "invalid table", table: "t; drop", columns: []string{"a", "b"}},
		{name: "invalid column", table: "t", columns: []string{"a", "a b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, f, _ := txOpenFake(t)
			ctx := context.Background()
			var bulkErr error
			err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
				_, bulkErr = tx.BulkInsert(ctx, tc.table, tc.columns, [][]any{{1, 2}})
				return nil
			})
			if err != nil {
				t.Fatalf("InTx: %v", err)
			}
			if !errors.Is(bulkErr, storage.ErrInvalidIdentifier) {
				t.Fatalf("BulkInsert error = %v, want wrapping ErrInvalidIdentifier", bulkErr)
			}
			if got := f.BulkInsertConnInTx(); len(got) != 0 {
				t.Fatalf("driver called for invalid identifier: BulkInsertConnInTx() = %v", got)
			}
		})
	}
}

func TestTxBulkInsertRowLengthMismatchSkipsDriver(t *testing.T) {
	db, f, _ := txOpenFake(t)
	ctx := context.Background()
	var bulkErr error
	err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
		_, bulkErr = tx.BulkInsert(ctx, "t", []string{"a", "b"}, [][]any{{1, 2}, {3}})
		return nil
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}
	if bulkErr == nil {
		t.Fatal("BulkInsert with a short row returned nil error")
	}
	if got := f.BulkInsertConnInTx(); len(got) != 0 {
		t.Fatalf("driver called for row length mismatch: BulkInsertConnInTx() = %v", got)
	}
}
