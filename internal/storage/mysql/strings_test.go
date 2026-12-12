// ASSUMPTIONS:
// - mysqlOpen and mysqlEachEngine are defined in conformance_test.go (same package) and are reused here.
// - schema.NewQueryGen(dialect).FormatQuery("?", s) returns the rendered SQL as a string.
// - db.Bun().Conn(ctx) returns (bun.Conn, error); bun.Conn offers NewInsert, NewSelect, ExecContext and Close.
// - The table is emptied with "DELETE FROM ?" between the two sql_mode passes so a lookup by value
//   finds exactly one row.
// - Rendering is checked on a dialect obtained from an opened MySQL/MariaDB storage.DB, since
//   bunDialect is unexported and only reachable through db.Bun().Dialect().

package mysql_test

import (
	"context"
	"testing"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

type mysqlStringRow struct {
	bun.BaseModel `bun:"table:mysql_string_rows"`

	ID  int64  `bun:"id,pk"`
	Val string `bun:"val"`
}

func TestMySQLCorrectionStringWithBackslashRendersAsHex(t *testing.T) {
	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		db := mysqlOpen(t, e)
		gen := schema.NewQueryGen(db.Bun().Dialect())

		cases := []struct {
			name  string
			value string
			want  string
		}{
			{name: "backslash", value: "a\\b", want: "_utf8mb4 X'615C62'"},
			{name: "quote without backslash", value: "it's", want: "'it''s'"},
			{name: "empty", value: "", want: "''"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := gen.FormatQuery("?", tc.value)
				if got != tc.want {
					t.Fatalf("FormatQuery(%#v) = %q, want %q", tc.value, got, tc.want)
				}
			})
		}
	})
}

func mysqlCreateStringTable(ctx context.Context, t *testing.T, db *bun.DB) {
	t.Helper()
	if _, err := db.ExecContext(ctx,
		"CREATE TABLE ? (? BIGINT NOT NULL PRIMARY KEY, ? VARCHAR(255) CHARACTER SET utf8mb4 NOT NULL)",
		bun.Ident("mysql_string_rows"), bun.Ident("id"), bun.Ident("val"),
	); err != nil {
		t.Fatalf("create mysql_string_rows: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), "DROP TABLE IF EXISTS ?", bun.Ident("mysql_string_rows")); err != nil {
			t.Errorf("drop mysql_string_rows: %v", err)
		}
	})
}

func TestMySQLCorrectionStringRoundTripsInBothSQLModes(t *testing.T) {
	values := []string{
		"C:\\dir\\file",
		"a\\'b",
		"\\",
		"end\\",
		"it's",
		"\u00e9\\x",
	}

	mysqlEachEngine(t, func(t *testing.T, e storage.Engine) {
		ctx := context.Background()
		db := mysqlOpen(t, e)
		mysqlCreateStringTable(ctx, t, db.Bun())

		conn, err := db.Bun().Conn(ctx)
		if err != nil {
			t.Fatalf("Conn: %v", err)
		}
		t.Cleanup(func() {
			if err := conn.Close(); err != nil {
				t.Errorf("close conn: %v", err)
			}
		})

		passes := []struct {
			name   string
			noBSE  bool
			idBase int64
		}{
			{name: "default sql_mode", noBSE: false, idBase: 1},
			{name: "NO_BACKSLASH_ESCAPES", noBSE: true, idBase: 101},
		}

		for _, pass := range passes {
			if _, err := conn.ExecContext(ctx, "DELETE FROM ?", bun.Ident("mysql_string_rows")); err != nil {
				t.Fatalf("%s: empty table: %v", pass.name, err)
			}
			if pass.noBSE {
				if _, err := conn.ExecContext(ctx,
					"SET SESSION sql_mode = CONCAT(@@SESSION.sql_mode, ',NO_BACKSLASH_ESCAPES')",
				); err != nil {
					t.Fatalf("%s: set sql_mode: %v", pass.name, err)
				}
			}

			for i, value := range values {
				id := pass.idBase + int64(i)

				row := mysqlStringRow{ID: id, Val: value}
				if _, err := conn.NewInsert().Model(&row).Exec(ctx); err != nil {
					t.Fatalf("%s: insert %q: %v", pass.name, value, err)
				}

				var got mysqlStringRow
				if err := conn.NewSelect().Model(&got).Where("? = ?", bun.Ident("id"), id).Scan(ctx); err != nil {
					t.Fatalf("%s: select id %d: %v", pass.name, id, err)
				}
				if got.Val != value {
					t.Errorf("%s: id %d read back %q, want %q", pass.name, id, got.Val, value)
				}

				var got2 mysqlStringRow
				if err := conn.NewSelect().Model(&got2).Where("? = ?", bun.Ident("val"), value).Scan(ctx); err != nil {
					t.Fatalf("%s: select by value %q: %v", pass.name, value, err)
				}
				if got2.ID != id {
					t.Errorf("%s: lookup by value %q found id %d, want %d", pass.name, value, got2.ID, id)
				}
			}
		}
	})
}
