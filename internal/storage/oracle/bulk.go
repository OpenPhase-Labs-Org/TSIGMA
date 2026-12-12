package oracle

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/uptrace/bun"
)

// bulkBatchRows caps the rows sent in one array-bound execution.
const bulkBatchRows = 10000

// BulkInsert inserts rows into table with go-ora array binding on the
// caller's transaction, so the rows commit or roll back with it. One
// INSERT ... VALUES (:1, ..., :n) is executed per batch of at most
// bulkBatchRows rows, with one slice argument per column holding that
// column's values for every row of the batch; go-ora binds the slices as
// arrays. Every value is a bound parameter; an instant is sent in UTC.
func (d *Driver) BulkInsert(ctx context.Context, tx bun.Tx, _ bun.Conn, table string, columns []string, rows [][]any) (int64, error) {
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

	query := bulkInsertSQL(table, columns)
	var total int64
	for start := 0; start < len(rows); start += bulkBatchRows {
		batch := rows[start:min(start+bulkBatchRows, len(rows))]
		res, err := tx.Tx.ExecContext(ctx, query, columnArrays(batch, len(columns))...)
		if err != nil {
			return 0, fmt.Errorf("bulk insert into %s: rows %d-%d: %w", table, start, start+len(batch)-1, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("bulk insert into %s: rows affected: %w", table, err)
		}
		total += n
	}
	return total, nil
}

// bulkInsertSQL renders INSERT INTO "table" ("c1", ...) VALUES (:1, ...).
// Every name has been validated.
func bulkInsertSQL(table string, columns []string) string {
	cols := make([]string, len(columns))
	binds := make([]string, len(columns))
	for i, c := range columns {
		cols[i] = quoteIdent(c)
		binds[i] = ":" + strconv.Itoa(i+1)
	}
	return "INSERT INTO " + quoteIdent(table) + " (" + strings.Join(cols, ", ") +
		") VALUES (" + strings.Join(binds, ", ") + ")"
}

// columnArrays turns rows into one slice per column, each holding that
// column's values for every row; a time.Time is converted to UTC.
func columnArrays(rows [][]any, ncols int) []any {
	arrays := make([]any, ncols)
	for j := range ncols {
		col := make([]any, len(rows))
		for i, row := range rows {
			v := row[j]
			if t, ok := v.(time.Time); ok {
				v = t.UTC()
			}
			col[i] = v
		}
		arrays[j] = col
	}
	return arrays
}
