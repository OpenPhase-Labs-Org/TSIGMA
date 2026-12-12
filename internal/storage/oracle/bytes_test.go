package oracle_test

// ASSUMPTIONS:
// oracleOpenDB(t *testing.T) (*storage.DB, storage.Config) exists in conformance_test.go (same package), wraps containertest.Start + storage.Open, and closes the DB in t.Cleanup.
// Passing a typed []byte (including a typed nil) to FormatQuery routes through the dialect's AppendBytes.

import (
	"bytes"
	"context"
	"testing"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/schema"
)

type oracleBytesRow struct {
	bun.BaseModel `bun:"table:oracle_bytes_rows"`
	ID            int64  `bun:"id,pk"`
	Payload       []byte `bun:"payload"`
}

func TestOracleCorrectionBytesRenderAsHextoraw(t *testing.T) {
	db, _ := oracleOpenDB(t)

	cases := []struct {
		name  string
		value []byte
		want  string
	}{
		{name: "nil renders NULL", value: nil, want: "NULL"},
		{name: "bytes render upper-case HEXTORAW", value: []byte{0x00, 0xAB, 0xFF}, want: "HEXTORAW('00ABFF')"},
		{name: "empty non-nil renders empty HEXTORAW", value: []byte{}, want: "HEXTORAW('')"},
		{name: "single low byte keeps leading zero", value: []byte{0x0A}, want: "HEXTORAW('0A')"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := schema.NewQueryGen(db.Bun().Dialect()).FormatQuery("?", tc.value)
			if got != tc.want {
				t.Fatalf("FormatQuery(%#v) = %q, want %q", tc.value, got, tc.want)
			}
		})
	}
}

func oracleCreateBytesTable(ctx context.Context, t *testing.T, db *bun.DB) {
	t.Helper()
	_, err := db.ExecContext(ctx,
		"CREATE TABLE ? (? NUMBER(19) NOT NULL PRIMARY KEY, ? RAW(2000))",
		bun.Ident("oracle_bytes_rows"), bun.Ident("id"), bun.Ident("payload"))
	if err != nil {
		t.Fatalf("create oracle_bytes_rows: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(),
			"DROP TABLE IF EXISTS ? PURGE", bun.Ident("oracle_bytes_rows")); err != nil {
			t.Errorf("drop oracle_bytes_rows: %v", err)
		}
	})
}

func TestOracleCorrectionBytesRoundTrip(t *testing.T) {
	ctx := context.Background()
	db, _ := oracleOpenDB(t)
	oracleCreateBytesTable(ctx, t, db.Bun())

	large := make([]byte, 2000)
	for i := range large {
		large[i] = byte(i)
	}

	cases := []struct {
		name    string
		id      int64
		payload []byte
	}{
		{name: "three bytes with zero", id: 1, payload: []byte{0x00, 0xAB, 0xFF}},
		{name: "2000 bytes at RAW limit", id: 2, payload: large},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := oracleBytesRow{ID: tc.id, Payload: tc.payload}
			if _, err := db.Bun().NewInsert().Model(&row).Exec(ctx); err != nil {
				t.Fatalf("insert: %v", err)
			}

			var got oracleBytesRow
			if err := db.Bun().NewSelect().Model(&got).
				Where("? = ?", bun.Ident("id"), row.ID).
				Scan(ctx); err != nil {
				t.Fatalf("select: %v", err)
			}
			if got.ID != row.ID {
				t.Fatalf("id = %d, want %d", got.ID, row.ID)
			}
			if !bytes.Equal(got.Payload, row.Payload) {
				t.Fatalf("payload mismatch: got %d bytes, want %d bytes", len(got.Payload), len(row.Payload))
			}
		})
	}
}
