package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// partitioner is the PostgreSQL storage.Partitioner. A TimescaleDB
// hypertable's partitions are its chunks; any other table's are the RANGE
// partitions of a declaratively partitioned table. Which one a table is is
// looked up on every call, since a Partitioner is given no Capabilities.
// Every value is a bound parameter; the DDL that cannot take parameters is
// rendered by the server's format() from bound values.
type partitioner struct{}

// tableKind says how a table is partitioned.
type tableKind int

const (
	kindPlain tableKind = iota
	kindDeclarative
	kindHypertable
)

// namedPartition is a partition with the schema its table lives in.
type namedPartition struct {
	schema string
	storage.Partition
}

// List returns the partitions of table ordered by Start. A declarative
// table's DEFAULT partition has no bounds and is not listed.
func (partitioner) List(ctx context.Context, db *bun.DB, table string) ([]storage.Partition, error) {
	_, kind, err := resolveTable(ctx, db, table)
	if err != nil {
		return nil, err
	}
	nps, err := listPartitions(ctx, db, table, kind)
	if err != nil {
		return nil, err
	}
	ps := make([]storage.Partition, 0, len(nps))
	for _, np := range nps {
		ps = append(ps, np.Partition)
	}
	return ps, nil
}

// Ensure creates the RANGE partition [start, start+interval) of a
// declarative table, named <table>_p<YYYYMMDD> (or _p<YYYYMMDD_HHMMSS> when
// start is not midnight UTC), unless a partition with exactly those bounds
// exists. On a hypertable, chunks are created by the inserts themselves, so
// Ensure sets the hypertable's chunk interval to interval; TimescaleDB
// aligns chunks to the Unix epoch in UTC.
func (partitioner) Ensure(ctx context.Context, db *bun.DB, table string, start time.Time, interval time.Duration) error {
	if interval <= 0 {
		return fmt.Errorf("%w: partition interval %v is not positive", storage.ErrInvalidConfig, interval)
	}
	schemaName, kind, err := resolveTable(ctx, db, table)
	if err != nil {
		return err
	}
	if kind == kindHypertable {
		_, err := db.DB.ExecContext(ctx,
			"SELECT set_chunk_time_interval(format('%I.%I', $1::text, $2::text)::regclass, make_interval(secs => $3))",
			schemaName, table, interval.Seconds())
		if err != nil {
			return fmt.Errorf("set chunk interval of %s: %w", table, err)
		}
		return nil
	}
	start = start.UTC()
	end := start.Add(interval)
	exists, err := hasPartition(ctx, db, table, kind, start, end)
	if err != nil || exists {
		return err
	}
	name := partitionName(table, start)
	if err := validIdents(name); err != nil {
		return fmt.Errorf("partition name of %s: %w", table, err)
	}
	var stmt string
	err = db.DB.QueryRowContext(ctx,
		"SELECT format('CREATE TABLE %I.%I PARTITION OF %I.%I FOR VALUES FROM (%L) TO (%L)', "+
			"$1::text, $2::text, $1::text, $3::text, $4::timestamptz, $5::timestamptz)",
		schemaName, name, table, start, end).Scan(&stmt)
	if err != nil {
		return fmt.Errorf("render partition %s: %w", name, err)
	}
	if _, err := db.DB.ExecContext(ctx, stmt); err != nil {
		// A concurrent Ensure may have created the same partition.
		if exists, lerr := hasPartition(ctx, db, table, kind, start, end); lerr == nil && exists {
			return nil
		}
		return fmt.Errorf("create partition %s: %w", name, err)
	}
	return nil
}

// Drop drops partition p of table - a RANGE partition or a chunk - with
// every row in it. p must name a partition of table with p's bounds.
func (partitioner) Drop(ctx context.Context, db *bun.DB, table string, p storage.Partition) error {
	_, kind, err := resolveTable(ctx, db, table)
	if err != nil {
		return err
	}
	nps, err := listPartitions(ctx, db, table, kind)
	if err != nil {
		return err
	}
	for _, np := range nps {
		if np.Name != p.Name {
			continue
		}
		if !np.Start.Equal(p.Start) || !np.End.Equal(p.End) {
			return fmt.Errorf("partition %s of %s is [%v, %v), not [%v, %v)",
				p.Name, table, np.Start.UTC(), np.End.UTC(), p.Start.UTC(), p.End.UTC())
		}
		if err := validIdents(np.schema, np.Name); err != nil {
			return fmt.Errorf("partition %s of %s: %w", p.Name, table, err)
		}
		if _, err := db.DB.ExecContext(ctx, "DROP TABLE "+quoteIdent(np.schema)+"."+quoteIdent(np.Name)); err != nil {
			return fmt.Errorf("drop partition %s: %w", p.Name, err)
		}
		return nil
	}
	return fmt.Errorf("%s is not a partition of %s", p.Name, table)
}

// partitionName names the partition of table starting at start (UTC).
func partitionName(table string, start time.Time) string {
	if start.Equal(start.Truncate(24 * time.Hour)) {
		return table + "_p" + start.Format("20060102")
	}
	return table + "_p" + start.Format("20060102_150405")
}

// resolveTable returns the schema table resolves to on the search path and
// how it is partitioned. A table that is neither partitioned nor a
// hypertable returns an error wrapping storage.ErrUnavailable.
func resolveTable(ctx context.Context, db *bun.DB, table string) (string, tableKind, error) {
	if err := validIdents(table); err != nil {
		return "", kindPlain, err
	}
	var schemaName, relkind string
	err := db.DB.QueryRowContext(ctx,
		"SELECT n.nspname, c.relkind::text FROM pg_class c "+
			"JOIN pg_namespace n ON n.oid = c.relnamespace "+
			"WHERE c.oid = to_regclass(quote_ident($1))",
		table).Scan(&schemaName, &relkind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", kindPlain, fmt.Errorf("table %s does not exist", table)
	}
	if err != nil {
		return "", kindPlain, fmt.Errorf("look up %s: %w", table, err)
	}
	if relkind == "p" {
		return schemaName, kindDeclarative, nil
	}
	hyper, err := isHypertable(ctx, db, schemaName, table)
	if err != nil {
		return "", kindPlain, err
	}
	if hyper {
		return schemaName, kindHypertable, nil
	}
	return "", kindPlain, fmt.Errorf("%w: %s is neither partitioned nor a hypertable", storage.ErrUnavailable, table)
}

// isHypertable reports whether schemaName.table is a TimescaleDB hypertable;
// without the extension nothing is.
func isHypertable(ctx context.Context, db *bun.DB, schemaName, table string) (bool, error) {
	ts, err := hasTimescaleDB(ctx, db.DB)
	if err != nil || !ts {
		return false, err
	}
	var hyper bool
	err = db.DB.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM timescaledb_information.hypertables "+
			"WHERE hypertable_schema = $1 AND hypertable_name = $2)",
		schemaName, table).Scan(&hyper)
	if err != nil {
		return false, fmt.Errorf("look up hypertable %s: %w", table, err)
	}
	return hyper, nil
}

// hasPartition reports whether table has a partition of exactly [start, end).
func hasPartition(ctx context.Context, db *bun.DB, table string, kind tableKind, start, end time.Time) (bool, error) {
	nps, err := listPartitions(ctx, db, table, kind)
	if err != nil {
		return false, err
	}
	for _, np := range nps {
		if np.Start.Equal(start) && np.End.Equal(end) {
			return true, nil
		}
	}
	return false, nil
}

// listPartitions returns the bounded partitions of table, ordered by Start.
func listPartitions(ctx context.Context, db *bun.DB, table string, kind tableKind) ([]namedPartition, error) {
	if kind == kindHypertable {
		return listChunks(ctx, db, table)
	}
	return listRangePartitions(ctx, db, table)
}

// hypertableOf is the WHERE condition that selects, from a
// timescaledb_information view, the rows of the hypertable that the table
// name bound as $1 resolves to on the search path.
const hypertableOf = "(hypertable_schema, hypertable_name) IN (" +
	"SELECT n.nspname, c.relname FROM pg_class c " +
	"JOIN pg_namespace n ON n.oid = c.relnamespace " +
	"WHERE c.oid = to_regclass(quote_ident($1::text)))"

// listChunks returns the chunks of hypertable table.
func listChunks(ctx context.Context, db *bun.DB, table string) ([]namedPartition, error) {
	rows, err := db.DB.QueryContext(ctx,
		"SELECT ch.chunk_schema, ch.chunk_name, ch.range_start, ch.range_end "+
			"FROM timescaledb_information.chunks ch "+
			"WHERE "+hypertableOf+" "+
			"ORDER BY ch.range_start, ch.chunk_name",
		table)
	if err != nil {
		return nil, fmt.Errorf("list chunks of %s: %w", table, err)
	}
	return scanPartitions(rows, table, false)
}

// listRangePartitions returns the RANGE partitions of a declarative table.
// The bounds are read back from the partition bound expression in the same
// session that rendered them, so the time zone round-trips; the DEFAULT
// partition is skipped, and any other bound that is not a FROM/TO range of
// instants is an error.
func listRangePartitions(ctx context.Context, db *bun.DB, table string) ([]namedPartition, error) {
	rows, err := db.DB.QueryContext(ctx,
		"SELECT nspname, relname, (m)[1]::timestamptz, (m)[2]::timestamptz FROM ("+
			"SELECT n.nspname, c.relname, pg_get_expr(c.relpartbound, c.oid) AS bound, "+
			"regexp_match(pg_get_expr(c.relpartbound, c.oid), "+
			"'^FOR VALUES FROM \\(''([^'']*)''\\) TO \\(''([^'']*)''\\)$') AS m "+
			"FROM pg_inherits i "+
			"JOIN pg_class c ON c.oid = i.inhrelid "+
			"JOIN pg_namespace n ON n.oid = c.relnamespace "+
			"WHERE i.inhparent = to_regclass(quote_ident($1))) p "+
			"WHERE bound <> 'DEFAULT' "+
			"ORDER BY 3 NULLS FIRST, 2",
		table)
	if err != nil {
		return nil, fmt.Errorf("list partitions of %s: %w", table, err)
	}
	return scanPartitions(rows, table, true)
}

// scanPartitions reads (schema, name, start, end) rows and closes rows. A
// NULL bound is an error: such a partition cannot be listed truthfully.
func scanPartitions(rows *sql.Rows, table string, declarative bool) (nps []namedPartition, err error) {
	defer func() {
		if cerr := rows.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("list partitions of %s: %w", table, cerr)
		}
	}()
	for rows.Next() {
		var np namedPartition
		var start, end sql.NullTime
		if err := rows.Scan(&np.schema, &np.Name, &start, &end); err != nil {
			return nil, fmt.Errorf("list partitions of %s: %w", table, err)
		}
		if !start.Valid || !end.Valid {
			what := "chunk"
			if declarative {
				what = "partition"
			}
			return nil, fmt.Errorf("%s %s of %s has no finite time range", what, np.Name, table)
		}
		np.Start, np.End = start.Time.UTC(), end.Time.UTC()
		nps = append(nps, np)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list partitions of %s: %w", table, err)
	}
	return nps, nil
}
