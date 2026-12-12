package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/uptrace/bun"
)

// BulkInsert copies rows into table with COPY, run on conn - the connection
// the caller's transaction was begun on - so the copied rows commit or roll
// back with that transaction. Every value travels in COPY's binary stream,
// never as SQL text.
func (d *Driver) BulkInsert(ctx context.Context, _ bun.Tx, conn bun.Conn, table string, columns []string, rows [][]any) (int64, error) {
	if err := validIdents(table); err != nil {
		return 0, err
	}
	if len(columns) == 0 {
		return 0, fmt.Errorf("bulk insert into %s: no columns", table)
	}
	if err := validIdents(columns...); err != nil {
		return 0, err
	}
	for i, row := range rows {
		if len(row) != len(columns) {
			return 0, fmt.Errorf("bulk insert into %s: row %d has %d values, want %d", table, i, len(row), len(columns))
		}
	}
	var n int64
	err := conn.Raw(func(dc any) error {
		sc, ok := dc.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("connection is %T, not a pgx stdlib connection", dc)
		}
		var cerr error
		n, cerr = sc.Conn().CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(rows))
		return cerr
	})
	if err != nil {
		return 0, fmt.Errorf("bulk insert into %s: %w", table, err)
	}
	return n, nil
}
