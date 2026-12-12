package mysql

import (
	"database/sql"
	"reflect"
	"time"

	"github.com/uptrace/bun/dialect/feature"
	"github.com/uptrace/bun/dialect/mysqldialect"
	"github.com/uptrace/bun/dialect/sqltype"
	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// datetimeType is the column type of a time.Time: microseconds, the
// precision every engine keeps.
const datetimeType = "DATETIME(6)"

// Feature sets mysqldialect's Init would add after sniffing the server
// version, fixed here by the configured engine instead (MySQL 9.7 and
// MariaDB 12.3, ADR-0012).
const (
	mysqlFeatures   = feature.CTE | feature.WithValues | feature.DeleteTableAlias
	mariadbFeatures = feature.CreateIndexIfNotExists | feature.DeleteReturning | feature.InsertReturning
)

// bunDialect is Bun's mysqldialect for one configured engine, with this
// engine's corrections, each pinned by a conformance test and listed in
// docs/developers/storage-bun-corrections.md:
//
//   - Init does not query the server; Features is fixed by the configured
//     engine (Open has already checked the server is that engine).
//   - OnTable: time.Time columns are DATETIME(6), not DATETIME (whole
//     seconds).
//   - AppendTime: instants are written in UTC, not as the zone's wall clock.
//   - OnTable: map columns are the native JSON type, not VARCHAR.
//
// It keeps its own Tables so Bun calls the corrected OnTable; the embedded
// dialect's Tables would call the uncorrected one.
type bunDialect struct {
	*mysqldialect.Dialect
	tables   *schema.Tables
	features feature.Feature
}

func newBunDialect(engine storage.Engine) *bunDialect {
	d := &bunDialect{Dialect: mysqldialect.New()}
	d.features = d.Dialect.Features() | mysqlFeatures
	if engine == storage.MariaDB {
		d.features = d.Dialect.Features() | mariadbFeatures
	}
	d.tables = schema.NewTables(d)
	return d
}

// Init does nothing: the feature set is fixed by the configured engine, so
// the server's version is not read here.
func (*bunDialect) Init(*sql.DB) {}

// Features returns mysqldialect's base features plus the configured
// engine's.
func (d *bunDialect) Features() feature.Feature { return d.features }

// Tables returns the table registry built on this dialect.
func (d *bunDialect) Tables() *schema.Tables { return d.tables }

// OnTable applies mysqldialect's type mapping, then maps time.Time columns
// to DATETIME(6) and map columns (written by Bun as JSON) to JSON.
func (d *bunDialect) OnTable(table *schema.Table) {
	var timestamps []*schema.Field
	for _, field := range table.FieldMap {
		if field.DiscoveredSQLType == sqltype.Timestamp {
			timestamps = append(timestamps, field)
		}
	}
	d.Dialect.OnTable(table)
	for _, field := range timestamps {
		field.DiscoveredSQLType = datetimeType
	}
	for _, field := range table.FieldMap {
		if field.IndirectType.Kind() == reflect.Map {
			field.DiscoveredSQLType = sqltype.JSON
		}
	}
}

// AppendTime writes tm as a UTC literal with microseconds.
func (*bunDialect) AppendTime(b []byte, tm time.Time) []byte {
	b = append(b, '\'')
	b = tm.UTC().AppendFormat(b, "2006-01-02 15:04:05.999999")
	return append(b, '\'')
}
