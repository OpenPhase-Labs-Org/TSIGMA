package mssql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// partitioner is the SQL Server storage.Partitioner. A partitioned table
// lives on a partition scheme over a RANGE RIGHT partition function on its
// time column (pf_<table>_<column>, ps_<table>_<column>, one per table).
// With boundaries b1 < b2 < ... < bn, partition k+1 holds [bk, bk+1); the
// partitions below b1 and from bn up are unbounded and are not listed. The
// function and scheme are looked up from the catalog on every call. Every
// value is a bound parameter; names placed in DDL are validated first.
type partitioner struct{}

// partitionScheme is how a table is partitioned.
type partitionScheme struct {
	function string
	scheme   string
	// bounds are the function's boundaries, ascending, in UTC.
	bounds []time.Time
}

// listed is a bounded partition with its partition number.
type listed struct {
	number int
	storage.Partition
}

// List returns the bounded partitions of table ordered by Start.
func (partitioner) List(ctx context.Context, db *bun.DB, table string) ([]storage.Partition, error) {
	ps, err := resolveTable(ctx, db, table)
	if err != nil {
		return nil, err
	}
	ls := ps.partitions(table)
	out := make([]storage.Partition, 0, len(ls))
	for _, l := range ls {
		out = append(out, l.Partition)
	}
	return out, nil
}

// Ensure makes [start, start+interval) a partition of table by splitting
// the partition function at start and at the end, unless a partition with
// exactly those bounds exists. A boundary strictly inside the range is an
// error: the range would span two partitions.
func (partitioner) Ensure(ctx context.Context, db *bun.DB, table string, start time.Time, interval time.Duration) error {
	if interval <= 0 {
		return fmt.Errorf("%w: partition interval %v is not positive", storage.ErrInvalidConfig, interval)
	}
	start = start.UTC()
	end := start.Add(interval)
	ps, err := resolveTable(ctx, db, table)
	if err != nil {
		return err
	}
	if ps.has(table, start, end) {
		return nil
	}
	for _, b := range ps.bounds {
		if b.After(start) && b.Before(end) {
			return fmt.Errorf("partition [%v, %v) of %s would span the boundary %v", start, end, table, b)
		}
	}
	err = db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		for _, at := range []time.Time{start, end} {
			if ps.isBound(at) {
				continue
			}
			if err := split(ctx, tx, ps, at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		// A concurrent Ensure may have created the same partition.
		if again, lerr := resolveTable(ctx, db, table); lerr == nil && again.has(table, start, end) {
			return nil
		}
		return fmt.Errorf("create partition [%v, %v) of %s: %w", start, end, table, err)
	}
	return nil
}

// split adds the boundary at to the partition function. The new partition
// goes to the filegroup of the partition being split.
func split(ctx context.Context, tx bun.Tx, ps partitionScheme, at time.Time) error {
	var filegroup string
	err := tx.Tx.QueryRowContext(ctx,
		"SELECT fg.name FROM sys.partition_schemes s "+
			"JOIN sys.destination_data_spaces dds ON dds.partition_scheme_id = s.data_space_id "+
			"JOIN sys.filegroups fg ON fg.data_space_id = dds.data_space_id "+
			"WHERE s.name = @p1 AND dds.destination_id = @p2",
		ps.scheme, ps.partitionOf(at)).Scan(&filegroup)
	if err != nil {
		return fmt.Errorf("filegroup of %s: %w", ps.scheme, err)
	}
	if err := validIdents(filegroup); err != nil {
		return fmt.Errorf("filegroup of %s: %w", ps.scheme, err)
	}
	_, err = tx.Tx.ExecContext(ctx,
		"ALTER PARTITION SCHEME "+quoteIdent(ps.scheme)+" NEXT USED "+quoteIdent(filegroup)+"; "+
			"ALTER PARTITION FUNCTION "+quoteIdent(ps.function)+"() SPLIT RANGE (CAST(@p1 AS DATETIME2(6)))",
		at)
	if err != nil {
		return fmt.Errorf("split %s at %v: %w", ps.function, at, err)
	}
	return nil
}

// Drop empties partition p of table and removes it: its rows are truncated,
// then one of its boundaries is merged away. The lowest partition merges
// its Start (into the unbounded partition below it), the highest its End
// (into the unbounded partition above it), and any other its Start, so the
// partition below it takes over the emptied range. p must name a partition
// of table with p's bounds.
func (partitioner) Drop(ctx context.Context, db *bun.DB, table string, p storage.Partition) error {
	ps, err := resolveTable(ctx, db, table)
	if err != nil {
		return err
	}
	ls := ps.partitions(table)
	for i, l := range ls {
		if l.Name != p.Name {
			continue
		}
		if !l.Start.Equal(p.Start) || !l.End.Equal(p.End) {
			return fmt.Errorf("partition %s of %s is [%v, %v), not [%v, %v)",
				p.Name, table, l.Start.UTC(), l.End.UTC(), p.Start.UTC(), p.End.UTC())
		}
		merge := l.Start
		if i == len(ls)-1 && i > 0 {
			merge = l.End
		}
		return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
			if _, err := tx.Tx.ExecContext(ctx, fmt.Sprintf("TRUNCATE TABLE %s WITH (PARTITIONS (%d))",
				quoteIdent(table), l.number)); err != nil {
				return fmt.Errorf("truncate partition %s: %w", p.Name, err)
			}
			if _, err := tx.Tx.ExecContext(ctx,
				"ALTER PARTITION FUNCTION "+quoteIdent(ps.function)+"() MERGE RANGE (CAST(@p1 AS DATETIME2(6)))",
				merge); err != nil {
				return fmt.Errorf("merge partition %s: %w", p.Name, err)
			}
			return nil
		})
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

// resolveTable returns the partition function and scheme table lives on,
// with the function's boundaries. A table that is not on a partition scheme
// returns an error wrapping storage.ErrUnavailable; a function that is not
// RANGE RIGHT is an error.
func resolveTable(ctx context.Context, db *bun.DB, table string) (partitionScheme, error) {
	if err := validIdents(table); err != nil {
		return partitionScheme{}, err
	}
	var exists bool
	err := db.DB.QueryRowContext(ctx,
		"SELECT CAST(CASE WHEN OBJECT_ID(QUOTENAME(@p1), N'U') IS NULL THEN 0 ELSE 1 END AS BIT)",
		table).Scan(&exists)
	if err != nil {
		return partitionScheme{}, fmt.Errorf("look up %s: %w", table, err)
	}
	if !exists {
		return partitionScheme{}, fmt.Errorf("table %s does not exist", table)
	}

	var ps partitionScheme
	var functionID int
	var right bool
	err = db.DB.QueryRowContext(ctx,
		"SELECT pf.function_id, pf.name, s.name, pf.boundary_value_on_right FROM sys.indexes i "+
			"JOIN sys.partition_schemes s ON s.data_space_id = i.data_space_id "+
			"JOIN sys.partition_functions pf ON pf.function_id = s.function_id "+
			"WHERE i.object_id = OBJECT_ID(QUOTENAME(@p1), N'U') AND i.index_id IN (0, 1)",
		table).Scan(&functionID, &ps.function, &ps.scheme, &right)
	if errors.Is(err, sql.ErrNoRows) {
		return partitionScheme{}, fmt.Errorf("%w: %s is not partitioned", storage.ErrUnavailable, table)
	}
	if err != nil {
		return partitionScheme{}, fmt.Errorf("look up partition scheme of %s: %w", table, err)
	}
	if !right {
		return partitionScheme{}, fmt.Errorf("partition function %s of %s is not RANGE RIGHT", ps.function, table)
	}
	if err := validIdents(ps.function, ps.scheme); err != nil {
		return partitionScheme{}, fmt.Errorf("partition scheme of %s: %w", table, err)
	}
	ps.bounds, err = boundaries(ctx, db, table, functionID)
	if err != nil {
		return partitionScheme{}, err
	}
	return ps, nil
}

// boundaries reads the boundaries of the partition function, ascending.
func boundaries(ctx context.Context, db *bun.DB, table string, functionID int) (bounds []time.Time, err error) {
	rows, err := db.DB.QueryContext(ctx,
		"SELECT CAST(value AS DATETIME2(6)) FROM sys.partition_range_values "+
			"WHERE function_id = @p1 ORDER BY boundary_id",
		functionID)
	if err != nil {
		return nil, fmt.Errorf("list partitions of %s: %w", table, err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("list partitions of %s: %w", table, cerr)
		}
	}()
	for rows.Next() {
		var b time.Time
		if err := rows.Scan(&b); err != nil {
			return nil, fmt.Errorf("list partitions of %s: %w", table, err)
		}
		bounds = append(bounds, b.UTC())
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list partitions of %s: %w", table, err)
	}
	return bounds, nil
}

// partitions returns the bounded partitions, ordered by Start.
func (ps partitionScheme) partitions(table string) []listed {
	if len(ps.bounds) < 2 {
		return nil
	}
	out := make([]listed, 0, len(ps.bounds)-1)
	for k := 0; k+1 < len(ps.bounds); k++ {
		start, end := ps.bounds[k], ps.bounds[k+1]
		out = append(out, listed{
			number:    k + 2,
			Partition: storage.Partition{Name: partitionName(table, start), Start: start, End: end},
		})
	}
	return out
}

// has reports whether there is a partition of exactly [start, end).
func (ps partitionScheme) has(table string, start, end time.Time) bool {
	for _, l := range ps.partitions(table) {
		if l.Start.Equal(start) && l.End.Equal(end) {
			return true
		}
	}
	return false
}

// isBound reports whether at is a boundary of the function.
func (ps partitionScheme) isBound(at time.Time) bool {
	for _, b := range ps.bounds {
		if b.Equal(at) {
			return true
		}
	}
	return false
}

// partitionOf returns the number of the partition that holds at: with RANGE
// RIGHT, one more than the number of boundaries at or below it.
func (ps partitionScheme) partitionOf(at time.Time) int {
	n := 1
	for _, b := range ps.bounds {
		if !b.After(at) {
			n++
		}
	}
	return n
}
