package mssql

import (
	"time"

	"github.com/uptrace/bun/dialect/mssqldialect"
	"github.com/uptrace/bun/dialect/sqltype"
	"github.com/uptrace/bun/schema"
)

// datetime2Type is the column type of a time.Time: microseconds, the
// precision every engine keeps.
const datetime2Type = "DATETIME2(6)"

// bunDialect is Bun's mssqldialect with this engine's corrections, each
// pinned by a conformance test and listed in
// docs/developers/storage-bun-corrections.md:
//
//   - OnTable: time.Time columns are DATETIME2(6), not DATETIME (about 3 ms).
//   - AppendTime: instants are written in UTC with microseconds, not as the
//     zone's wall clock with milliseconds.
//
// It keeps its own Tables so Bun calls the corrected OnTable; the embedded
// dialect's Tables would call the uncorrected one.
type bunDialect struct {
	*mssqldialect.Dialect
	tables *schema.Tables
}

func newBunDialect() *bunDialect {
	d := &bunDialect{Dialect: mssqldialect.New()}
	d.tables = schema.NewTables(d)
	return d
}

// Tables returns the table registry built on this dialect.
func (d *bunDialect) Tables() *schema.Tables { return d.tables }

// OnTable applies mssqldialect's type mapping, then maps time.Time columns
// to DATETIME2(6).
func (d *bunDialect) OnTable(table *schema.Table) {
	var timestamps []*schema.Field
	for _, field := range table.FieldMap {
		if field.DiscoveredSQLType == sqltype.Timestamp {
			timestamps = append(timestamps, field)
		}
	}
	d.Dialect.OnTable(table)
	for _, field := range timestamps {
		field.DiscoveredSQLType = datetime2Type
	}
}

// AppendTime writes tm as a UTC literal with microseconds.
func (*bunDialect) AppendTime(b []byte, tm time.Time) []byte {
	b = append(b, '\'')
	b = tm.UTC().AppendFormat(b, "2006-01-02 15:04:05.999999")
	b = append(b, '\'')
	return b
}
