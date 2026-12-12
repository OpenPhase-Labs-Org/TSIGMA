package oracle

import (
	"reflect"
	"time"

	"github.com/uptrace/bun/dialect/feature"
	"github.com/uptrace/bun/dialect/oracledialect"
	"github.com/uptrace/bun/dialect/sqltype"
	"github.com/uptrace/bun/schema"
)

// bunDialect is Bun's oracledialect with this engine's corrections, each
// pinned by a conformance test and listed in
// docs/developers/storage-bun-corrections.md:
//
//   - Features: OffsetFetch is declared, so Limit/Offset render as
//     OFFSET n ROWS FETCH NEXT m ROWS ONLY instead of LIMIT/OFFSET, which
//     Oracle rejects.
//   - AppendTime: instants are written as UTC TIMESTAMP literals with
//     microseconds, not as the zone's wall clock.
//   - OnTable: map columns are the native JSON type, not VARCHAR.
//   - AppendBytes: byte slices are written as HEXTORAW('<HEX>'), not 0x...
//     hex, which Oracle rejects; nil stays NULL.
//
// It keeps its own Tables so Bun calls the corrected OnTable; the embedded
// dialect's Tables would call the uncorrected one.
type bunDialect struct {
	*oracledialect.Dialect
	tables *schema.Tables
}

func newBunDialect() *bunDialect {
	d := &bunDialect{Dialect: oracledialect.New()}
	d.tables = schema.NewTables(d)
	return d
}

// Tables returns the table registry built on this dialect.
func (d *bunDialect) Tables() *schema.Tables { return d.tables }

// Features adds OffsetFetch to oracledialect's features.
func (d *bunDialect) Features() feature.Feature {
	return d.Dialect.Features() | feature.OffsetFetch
}

// OnTable applies oracledialect's type mapping, then maps map columns
// (written by Bun as JSON) to the native JSON type.
func (d *bunDialect) OnTable(table *schema.Table) {
	d.Dialect.OnTable(table)
	for _, field := range table.FieldMap {
		if field.IndirectType.Kind() == reflect.Map {
			field.DiscoveredSQLType = sqltype.JSON
		}
	}
}

// AppendTime writes tm as a UTC TIMESTAMP literal with microseconds. The
// zero time stays NULL, as in oracledialect.
func (*bunDialect) AppendTime(b []byte, tm time.Time) []byte {
	if tm.IsZero() {
		return append(b, "NULL"...)
	}
	b = append(b, "TIMESTAMP '"...)
	b = tm.UTC().AppendFormat(b, "2006-01-02 15:04:05.000000")
	return append(b, '\'')
}

// upperHex is the digit table for AppendBytes; HEXTORAW takes upper-case.
const upperHex = "0123456789ABCDEF"

// AppendBytes writes bs as a HEXTORAW('<HEX>') literal with upper-case
// digits, two per byte. nil stays NULL; an empty non-nil slice renders
// an empty HEXTORAW literal, which Oracle treats as NULL.
func (*bunDialect) AppendBytes(b, bs []byte) []byte {
	if bs == nil {
		return append(b, "NULL"...)
	}
	b = append(b, "HEXTORAW('"...)
	for _, c := range bs {
		b = append(b, upperHex[c>>4], upperHex[c&0x0F])
	}
	return append(b, "')"...)
}
