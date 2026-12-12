package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// rangeColumns is the PARTITION_METHOD of a table partitioned by RANGE
// COLUMNS.
const rangeColumns = "RANGE COLUMNS"

// maxValue is the PARTITION_DESCRIPTION of the catch-all partition.
const maxValue = "MAXVALUE"

// lowestName names the partition below every bound when a split has to
// create it.
const lowestName = "p_min"

// boundLayout is how a DATETIME bound reads in PARTITION_DESCRIPTION.
const boundLayout = "2006-01-02 15:04:05.999999"

// partitioner is the MySQL/MariaDB storage.Partitioner. A partitioned table
// is partitioned BY RANGE COLUMNS on its time column; partition k holds
// [upper bound of k-1, upper bound of k). The first partition has no lower
// bound and a MAXVALUE partition no upper bound; neither is listed. A
// partition is named p_YYYYMMDD after its UTC start day, with _Nd for one
// of N > 1 days. The partitions are read from information_schema on every
// call. Every value and name in the DDL is a Bun argument: names are
// validated and rendered as quoted identifiers, bounds are instants Bun
// renders as UTC literals.
type partitioner struct{}

// rangePart is one partition of a table as the catalog lists it.
type rangePart struct {
	name     string
	hasLower bool
	lower    time.Time
	// max is set for the MAXVALUE partition, which has no upper bound.
	max   bool
	upper time.Time
}

// listed reports whether p has both bounds.
func (p rangePart) listed() bool { return p.hasLower && !p.max }

// List returns the bounded partitions of table ordered by Start.
func (partitioner) List(ctx context.Context, db *bun.DB, table string) ([]storage.Partition, error) {
	parts, err := readParts(ctx, db, table)
	if err != nil {
		return nil, err
	}
	var out []storage.Partition
	for _, p := range parts {
		if p.listed() {
			out = append(out, storage.Partition{Name: p.name, Start: p.lower, End: p.upper})
		}
	}
	return out, nil
}

// Ensure makes [start, start+interval) a partition of table by splitting
// the partitions that hold start and the end there, unless a partition with
// exactly those bounds exists. A bound strictly inside the range is an
// error: the range would span two partitions. A bound past the last
// partition of a table without a MAXVALUE partition is added.
func (partitioner) Ensure(ctx context.Context, db *bun.DB, table string, start time.Time, interval time.Duration) error {
	if interval <= 0 {
		return fmt.Errorf("%w: partition interval %v is not positive", storage.ErrInvalidConfig, interval)
	}
	start = start.UTC()
	end := start.Add(interval)
	parts, err := readParts(ctx, db, table)
	if err != nil {
		return err
	}
	if hasRange(parts, start, end) {
		return nil
	}
	for _, p := range parts {
		if !p.max && p.upper.After(start) && p.upper.Before(end) {
			return fmt.Errorf("partition [%v, %v) of %s would span the bound %v", start, end, table, p.upper)
		}
	}
	for _, at := range []time.Time{start, end} {
		if err := splitAt(ctx, db, table, at); err != nil {
			// A concurrent Ensure may have created the same partition.
			if again, rerr := readParts(ctx, db, table); rerr == nil && hasRange(again, start, end) {
				return nil
			}
			return fmt.Errorf("create partition [%v, %v) of %s: %w", start, end, table, err)
		}
	}
	return nil
}

// splitAt makes at a bound of table: the partition holding at is split in
// two there, or, past the last bound of a table without a MAXVALUE
// partition, a partition up to at is added.
func splitAt(ctx context.Context, db *bun.DB, table string, at time.Time) error {
	parts, err := readParts(ctx, db, table)
	if err != nil {
		return err
	}
	for _, p := range parts {
		if !p.max && p.upper.Equal(at) {
			return nil
		}
	}
	for _, p := range parts {
		if !p.max && !p.upper.After(at) {
			continue
		}
		var lowerName string
		switch {
		case p.hasLower:
			lowerName = partitionName(p.lower, at.Sub(p.lower))
		case !p.max:
			lowerName = p.name
		default:
			lowerName = lowestName
		}
		upperName, upperBound := p.name, any(bun.Safe(maxValue))
		if !p.max {
			upperName, upperBound = partitionName(at, p.upper.Sub(at)), p.upper
		}
		_, err := db.ExecContext(ctx,
			"ALTER TABLE ? REORGANIZE PARTITION ? INTO "+
				"(PARTITION ? VALUES LESS THAN (?), PARTITION ? VALUES LESS THAN (?))",
			bun.Ident(table), bun.Ident(p.name),
			bun.Ident(lowerName), at, bun.Ident(upperName), upperBound)
		if err != nil {
			return fmt.Errorf("split partition %s of %s at %v: %w", p.name, table, at, err)
		}
		return nil
	}
	last := parts[len(parts)-1]
	_, err = db.ExecContext(ctx,
		"ALTER TABLE ? ADD PARTITION (PARTITION ? VALUES LESS THAN (?))",
		bun.Ident(table), bun.Ident(partitionName(last.upper, at.Sub(last.upper))), at)
	if err != nil {
		return fmt.Errorf("add partition of %s up to %v: %w", table, at, err)
	}
	return nil
}

// Drop empties partition p of table and removes it: its rows are truncated,
// then it is merged into a neighbour. The highest bounded partition merges
// into the MAXVALUE partition above it, when there is one; any other merges
// into the partition below it, which takes over the emptied range (and is
// renamed for its new length when it is bounded). p must name a partition
// of table with p's bounds.
func (partitioner) Drop(ctx context.Context, db *bun.DB, table string, p storage.Partition) error {
	parts, err := readParts(ctx, db, table)
	if err != nil {
		return err
	}
	for i, l := range parts {
		if l.name != p.Name || !l.listed() {
			continue
		}
		if !l.lower.Equal(p.Start.UTC()) || !l.upper.Equal(p.End.UTC()) {
			return fmt.Errorf("partition %s of %s is [%v, %v), not [%v, %v)",
				p.Name, table, l.lower, l.upper, p.Start.UTC(), p.End.UTC())
		}
		if _, err := db.ExecContext(ctx, "ALTER TABLE ? TRUNCATE PARTITION ?",
			bun.Ident(table), bun.Ident(l.name)); err != nil {
			return fmt.Errorf("truncate partition %s: %w", p.Name, err)
		}
		lowest := i == 0 || !parts[i-1].hasLower
		if next := i + 1; next < len(parts) && parts[next].max && !lowest {
			up := parts[next]
			_, err = db.ExecContext(ctx,
				"ALTER TABLE ? REORGANIZE PARTITION ?, ? INTO (PARTITION ? VALUES LESS THAN (?))",
				bun.Ident(table), bun.Ident(l.name), bun.Ident(up.name), bun.Ident(up.name), bun.Safe(maxValue))
		} else {
			down := parts[i-1]
			name := down.name
			if down.hasLower {
				name = partitionName(down.lower, l.upper.Sub(down.lower))
			}
			_, err = db.ExecContext(ctx,
				"ALTER TABLE ? REORGANIZE PARTITION ?, ? INTO (PARTITION ? VALUES LESS THAN (?))",
				bun.Ident(table), bun.Ident(down.name), bun.Ident(l.name), bun.Ident(name), l.upper)
		}
		if err != nil {
			return fmt.Errorf("merge partition %s: %w", p.Name, err)
		}
		return nil
	}
	return fmt.Errorf("%s is not a partition of %s", p.Name, table)
}

// partitionName names the partition starting at start (UTC) that is d
// long: p_YYYYMMDD for one day, p_YYYYMMDD_Nd for N whole days. A start
// that is not midnight adds _HHMMSS, and a length that is not whole days
// is given in hours (_Nh) or seconds (_Ns).
func partitionName(start time.Time, d time.Duration) string {
	start = start.UTC()
	name := "p_" + start.Format("20060102")
	if !start.Equal(start.Truncate(24 * time.Hour)) {
		name += start.Format("_150405")
	}
	switch {
	case d == 24*time.Hour:
		return name
	case d%(24*time.Hour) == 0:
		return name + "_" + strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d"
	case d%time.Hour == 0:
		return name + "_" + strconv.FormatInt(int64(d/time.Hour), 10) + "h"
	default:
		return name + "_" + strconv.FormatInt(int64(d/time.Second), 10) + "s"
	}
}

// hasRange reports whether a partition is exactly [start, end).
func hasRange(parts []rangePart, start, end time.Time) bool {
	for _, p := range parts {
		if p.listed() && p.lower.Equal(start) && p.upper.Equal(end) {
			return true
		}
	}
	return false
}

// readParts returns the partitions of table in the current database in
// order. A table that is not partitioned returns an error wrapping
// storage.ErrUnavailable; one partitioned by anything but RANGE COLUMNS on
// a time column is an error.
func readParts(ctx context.Context, db *bun.DB, table string) (parts []rangePart, err error) {
	if err := validIdents(table); err != nil {
		return nil, err
	}
	rows, err := db.DB.QueryContext(ctx,
		"SELECT PARTITION_NAME, PARTITION_METHOD, PARTITION_DESCRIPTION FROM information_schema.PARTITIONS "+
			"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? ORDER BY PARTITION_ORDINAL_POSITION",
		table)
	if err != nil {
		return nil, fmt.Errorf("list partitions of %s: %w", table, err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("list partitions of %s: %w", table, cerr)
		}
	}()
	found := false
	var prev *rangePart
	for rows.Next() {
		found = true
		var name, method, desc sql.NullString
		if err := rows.Scan(&name, &method, &desc); err != nil {
			return nil, fmt.Errorf("list partitions of %s: %w", table, err)
		}
		if !name.Valid {
			return nil, fmt.Errorf("%w: %s is not partitioned", storage.ErrUnavailable, table)
		}
		if method.String != rangeColumns {
			return nil, fmt.Errorf("%s is partitioned by %s, not %s", table, method.String, rangeColumns)
		}
		if err := validIdents(name.String); err != nil {
			return nil, fmt.Errorf("partition of %s: %w", table, err)
		}
		p := rangePart{name: name.String}
		if prev != nil {
			if prev.max {
				return nil, fmt.Errorf("partition %s of %s follows the MAXVALUE partition", p.name, table)
			}
			p.hasLower, p.lower = true, prev.upper
		}
		if strings.EqualFold(desc.String, maxValue) {
			p.max = true
		} else {
			p.upper, err = time.ParseInLocation(boundLayout, strings.Trim(desc.String, "'"), time.UTC)
			if err != nil {
				return nil, fmt.Errorf("partition %s of %s: bound %q is not a time: %w", p.name, table, desc.String, err)
			}
		}
		parts = append(parts, p)
		prev = &parts[len(parts)-1]
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list partitions of %s: %w", table, err)
	}
	if !found {
		return nil, fmt.Errorf("table %s does not exist", table)
	}
	return parts, nil
}
