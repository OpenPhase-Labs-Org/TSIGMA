package mssql

import (
	"context"
	"errors"
	"fmt"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/uptrace/bun"
)

// BulkInsert copies rows into table with the driver's bulk copy, prepared
// on the caller's transaction so the copied rows commit or roll back with
// it. Every value travels in the bulk-load stream, never as SQL text; an
// instant is sent in UTC. Bulk options are the driver defaults, as the plan
// specifies.
func (d *Driver) BulkInsert(ctx context.Context, tx bun.Tx, _ bun.Conn, table string, columns []string, rows [][]any) (n int64, err error) {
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

	stmt, err := tx.PrepareContext(ctx, mssql.CopyIn(table, mssql.BulkOptions{}, columns...))
	if err != nil {
		return 0, fmt.Errorf("bulk insert into %s: prepare: %w", table, err)
	}
	defer func() {
		if cerr := stmt.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("bulk insert into %s: close: %w", table, cerr))
			n = 0
		}
	}()

	vals := make([]any, len(columns))
	for i, row := range rows {
		for j, v := range row {
			if t, ok := v.(time.Time); ok {
				v = t.UTC()
			}
			vals[j] = v
		}
		if _, err := stmt.ExecContext(ctx, vals...); err != nil {
			return 0, fmt.Errorf("bulk insert into %s: row %d: %w", table, i, err)
		}
	}
	res, err := stmt.ExecContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("bulk insert into %s: %w", table, err)
	}
	n, err = res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("bulk insert into %s: rows affected: %w", table, err)
	}
	return n, nil
}
