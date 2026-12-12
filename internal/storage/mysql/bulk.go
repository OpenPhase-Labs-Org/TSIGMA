package mysql

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/uptrace/bun"
)

// maxPlaceholders is the most parameters one prepared statement may carry.
const maxPlaceholders = 65535

// packetMargin is kept free in every packet for the protocol's own framing.
const packetMargin = 64 << 10

// Encoded sizes, in bytes, used to keep every packet of a batch under the
// server's max_allowed_packet: the parameter type sent per value, a fixed
// value, and the length prefix of a variable-length value.
const (
	paramTypeBytes   = 2
	fixedValueBytes  = 12
	lengthPrefixSize = 9
)

// BulkInsert inserts rows into table with multi-row INSERT statements on the
// caller's transaction, so the rows commit or roll back with it. Every value
// is a bound parameter of a server-side prepared statement; an instant is
// sent in UTC. Rows are split into batches so that no statement carries
// more than 65535 parameters and neither its text nor its parameters exceed
// the server's max_allowed_packet. LOAD DATA LOCAL INFILE is never used.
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
	if len(rows) == 0 {
		return 0, nil
	}

	var maxPacket int64
	if err := tx.Tx.QueryRowContext(ctx, "SELECT @@max_allowed_packet").Scan(&maxPacket); err != nil {
		return 0, fmt.Errorf("bulk insert into %s: read max_allowed_packet: %w", table, err)
	}
	budget := maxPacket - packetMargin
	if budget <= 0 {
		return 0, fmt.Errorf("bulk insert into %s: max_allowed_packet %d is too small", table, maxPacket)
	}

	head := bulkInsertHead(table, columns)
	tuple := "(" + strings.TrimSuffix(strings.Repeat("?, ", len(columns)), ", ") + ")"
	maxRows := maxPlaceholders / len(columns)

	var total int64
	for start := 0; start < len(rows); {
		end := start
		text := int64(len(head))
		var args int64
		for end < len(rows) && end-start < maxRows {
			rowText := int64(len(tuple) + 2)
			rowArgs := rowBytes(rows[end])
			if end > start && (text+rowText > budget || args+rowArgs > budget) {
				break
			}
			text += rowText
			args += rowArgs
			end++
		}
		if text > budget || args > budget {
			return 0, fmt.Errorf("bulk insert into %s: row %d does not fit in max_allowed_packet %d", table, start, maxPacket)
		}
		batch := rows[start:end]
		query := head + strings.TrimSuffix(strings.Repeat(tuple+", ", len(batch)), ", ")
		res, err := tx.Tx.ExecContext(ctx, query, flatten(batch, len(columns))...)
		if err != nil {
			return 0, fmt.Errorf("bulk insert into %s: rows %d-%d: %w", table, start, end-1, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("bulk insert into %s: rows affected: %w", table, err)
		}
		total += n
		start = end
	}
	return total, nil
}

// bulkInsertHead renders INSERT INTO `table` (`c1`, ...) VALUES . Every
// name has been validated.
func bulkInsertHead(table string, columns []string) string {
	cols := make([]string, len(columns))
	for i, c := range columns {
		cols[i] = quoteIdent(c)
	}
	return "INSERT INTO " + quoteIdent(table) + " (" + strings.Join(cols, ", ") + ") VALUES "
}

// rowBytes estimates, from above, the bytes row's values take in a
// statement's parameters.
func rowBytes(row []any) int64 {
	var n int64
	for _, v := range row {
		n += paramTypeBytes
		switch v := v.(type) {
		case nil:
		case string:
			n += int64(len(v)) + lengthPrefixSize
		case []byte:
			n += int64(len(v)) + lengthPrefixSize
		default:
			n += fixedValueBytes + lengthPrefixSize
		}
	}
	return n
}

// flatten lays the rows' values out in statement order; a time.Time is
// converted to UTC.
func flatten(rows [][]any, ncols int) []any {
	out := make([]any, 0, len(rows)*ncols)
	for _, row := range rows {
		for _, v := range row {
			if t, ok := v.(time.Time); ok {
				v = t.UTC()
			}
			out = append(out, v)
		}
	}
	return out
}
