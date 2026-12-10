package postgres

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/uptrace/bun"
)

// maxBindParams is PostgreSQL's limit on bound parameters in one statement.
const maxBindParams = 65535

// BulkInsert inserts rows into table with multi-row INSERT statements run on
// the transaction, every value a bound parameter, batched so no statement
// exceeds the parameter limit. COPY would need the transaction's own
// connection, which bun.Tx does not expose; COPY on another connection would
// escape the transaction and not roll back with it.
func (d *Driver) BulkInsert(ctx context.Context, tx bun.Tx, table string, columns []string, rows [][]any) (int64, error) {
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
	quoted := make([]string, len(columns))
	for i, c := range columns {
		quoted[i] = quoteIdent(c)
	}
	prefix := "INSERT INTO " + quoteIdent(table) + " (" + strings.Join(quoted, ", ") + ") VALUES "
	perStmt := maxBindParams / len(columns)

	var total int64
	for len(rows) > 0 {
		batch := rows[:min(perStmt, len(rows))]
		rows = rows[len(batch):]
		query, args := bulkStatement(prefix, batch)
		res, err := tx.Tx.ExecContext(ctx, query, args...)
		if err != nil {
			return 0, fmt.Errorf("bulk insert into %s: %w", table, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("bulk insert into %s: %w", table, err)
		}
		total += n
	}
	return total, nil
}

// bulkStatement renders one multi-row INSERT for batch with a $n
// placeholder per value, and returns the values in placeholder order.
func bulkStatement(prefix string, batch [][]any) (string, []any) {
	var sb strings.Builder
	sb.WriteString(prefix)
	args := make([]any, 0, len(batch)*len(batch[0]))
	for i, row := range batch {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteByte('(')
		for j, v := range row {
			if j > 0 {
				sb.WriteString(", ")
			}
			args = append(args, v)
			sb.WriteString("$" + strconv.Itoa(len(args)))
		}
		sb.WriteByte(')')
	}
	return sb.String(), args
}
