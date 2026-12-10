package storage

import (
	"context"
	"fmt"
	"time"
)

// ListPartitions returns the time-range partitions of table ordered by
// Start (ADR-0013). A partition without bounds, such as a DEFAULT
// partition, is not listed. An invalid table returns an error wrapping
// ErrInvalidIdentifier; an engine without partitioning returns an error
// wrapping ErrUnavailable. Neither runs anything.
func (db *DB) ListPartitions(ctx context.Context, table string) ([]Partition, error) {
	if err := db.partitionable("list partitions", table); err != nil {
		return nil, err
	}
	ps, err := db.driver.Partitioner().List(ctx, db.bun, table)
	if err != nil {
		return nil, fmt.Errorf("storage: list partitions of %s: %w", table, err)
	}
	return ps, nil
}

// EnsurePartition makes sure table can hold rows in [start, start+interval)
// in UTC; when the partition already exists nothing changes. An invalid
// table, a non-positive interval or an engine without partitioning returns
// an error and runs nothing.
func (db *DB) EnsurePartition(ctx context.Context, table string, start time.Time, interval time.Duration) error {
	if err := db.partitionable("ensure partition", table); err != nil {
		return err
	}
	if interval <= 0 {
		return fmt.Errorf("%w: ensure partition interval %v is not positive", ErrInvalidConfig, interval)
	}
	if err := db.driver.Partitioner().Ensure(ctx, db.bun, table, start.UTC(), interval); err != nil {
		return fmt.Errorf("storage: ensure partition of %s: %w", table, err)
	}
	return nil
}

// DropPartition drops partition p of table, and with it every row in it.
// p is one ListPartitions returned. An invalid table or an engine without
// partitioning returns an error and runs nothing.
func (db *DB) DropPartition(ctx context.Context, table string, p Partition) error {
	if err := db.partitionable("drop partition", table); err != nil {
		return err
	}
	if err := db.driver.Partitioner().Drop(ctx, db.bun, table, p); err != nil {
		return fmt.Errorf("storage: drop partition %s of %s: %w", p.Name, table, err)
	}
	return nil
}

// partitionable checks table and the Partitioning capability for op.
func (db *DB) partitionable(op, table string) error {
	if err := ValidIdentifier(table); err != nil {
		return fmt.Errorf("storage: %s: %w", op, err)
	}
	if !db.caps.Partitioning {
		return fmt.Errorf("storage: %s: %w: %s has no partitioning", op, ErrUnavailable, db.Engine())
	}
	return nil
}

// EnableAudit creates <table>_audit and the triggers that write one row to
// it for every INSERT, UPDATE and DELETE of spec.Table, naming the
// transaction's user (decision 10). Running it again is not an error. An
// empty key or an invalid name in spec returns an error wrapping
// ErrInvalidIdentifier and runs nothing.
func (db *DB) EnableAudit(ctx context.Context, spec AuditSpec) error {
	if err := ValidIdentifier(spec.Table); err != nil {
		return fmt.Errorf("storage: enable audit table: %w", err)
	}
	if len(spec.KeyColumns) == 0 {
		return fmt.Errorf("storage: enable audit: %w: no key columns", ErrInvalidIdentifier)
	}
	if err := validIdentifiers("enable audit key column", spec.KeyColumns); err != nil {
		return err
	}
	if err := validIdentifiers("enable audit column", spec.Columns); err != nil {
		return err
	}
	if err := db.driver.EnableAudit(ctx, db.bun, spec); err != nil {
		return fmt.Errorf("storage: enable audit on %s: %w", spec.Table, err)
	}
	return nil
}

// EnableTimeSeries makes spec.Table a time-series table chunked on
// spec.TimeColumn, with native compression after spec.CompressAfter where
// the engine has it. Running it again is not an error. An engine or
// configuration without time-series support returns an error wrapping
// ErrUnavailable; an invalid name in spec returns an error wrapping
// ErrInvalidIdentifier. Neither changes anything.
func (db *DB) EnableTimeSeries(ctx context.Context, spec TimeSeriesSpec) error {
	if err := ValidIdentifier(spec.Table); err != nil {
		return fmt.Errorf("storage: enable time series table: %w", err)
	}
	if err := ValidIdentifier(spec.TimeColumn); err != nil {
		return fmt.Errorf("storage: enable time series time column: %w", err)
	}
	if err := validIdentifiers("enable time series segment by", spec.SegmentBy); err != nil {
		return err
	}
	if err := validIdentifiers("enable time series order by", spec.OrderBy); err != nil {
		return err
	}
	if spec.Chunk <= 0 {
		return fmt.Errorf("%w: time series chunk %v is not positive", ErrInvalidConfig, spec.Chunk)
	}
	if spec.CompressAfter < 0 {
		return fmt.Errorf("%w: time series compress after %v is negative", ErrInvalidConfig, spec.CompressAfter)
	}
	if err := db.driver.EnableTimeSeries(ctx, db.bun, spec); err != nil {
		return fmt.Errorf("storage: enable time series on %s: %w", spec.Table, err)
	}
	return nil
}

// BulkInsert inserts rows into table in the transaction and returns how
// many it inserted; each row holds one value per column, in order, and
// every value is sent as a bound parameter. No rows returns 0 and runs
// nothing. An invalid name, or a row whose length differs from columns,
// returns an error before anything is sent. A failing row fails the call;
// the transaction then rolls back as a whole.
func (tx *Tx) BulkInsert(ctx context.Context, table string, columns []string, rows [][]any) (int64, error) {
	if err := ValidIdentifier(table); err != nil {
		return 0, fmt.Errorf("storage: bulk insert table: %w", err)
	}
	if len(columns) == 0 {
		return 0, fmt.Errorf("storage: bulk insert: %w: no columns", ErrInvalidIdentifier)
	}
	if err := validIdentifiers("bulk insert column", columns); err != nil {
		return 0, err
	}
	for i, row := range rows {
		if len(row) != len(columns) {
			return 0, fmt.Errorf("storage: bulk insert: row %d has %d values, want %d", i, len(row), len(columns))
		}
	}
	if len(rows) == 0 {
		return 0, nil
	}
	n, err := tx.driver.BulkInsert(ctx, tx.tx, tx.conn, table, columns, rows)
	if err != nil {
		return 0, fmt.Errorf("storage: bulk insert into %s: %w", table, err)
	}
	return n, nil
}

// validIdentifiers checks every name, labelling a failure with what.
func validIdentifiers(what string, names []string) error {
	for _, n := range names {
		if err := ValidIdentifier(n); err != nil {
			return fmt.Errorf("storage: %s: %w", what, err)
		}
	}
	return nil
}
