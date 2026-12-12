package oracle

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// partitioner is the Oracle storage.Partitioner for interval-partitioned
// tables (PARTITION BY RANGE (ts) INTERVAL (...)). Oracle creates an
// interval partition, with a system name, when the first row for it is
// inserted, so Ensure creates nothing: it only checks that the table is
// interval-partitioned with the requested interval. List reads the
// partitions and their bounds from the data dictionary; the first
// partition, which has no lower bound, and a MAXVALUE partition, which has
// no upper bound, are not listed. Every value is a bound parameter; names
// placed in DDL are validated first.
type partitioner struct{}

// List returns the bounded partitions of table ordered by Start.
func (partitioner) List(ctx context.Context, db *bun.DB, table string) ([]storage.Partition, error) {
	pt, err := resolveTable(ctx, db, table)
	if err != nil {
		return nil, err
	}
	return pt.partitions, nil
}

// Ensure checks that table is interval-partitioned with interval. Rows in
// [start, start+interval) then always have a partition: Oracle creates it
// on the first insert. A table without partitions returns an error wrapping
// storage.ErrUnavailable; a table partitioned another way, or with another
// interval, returns an error wrapping storage.ErrUnsupported.
func (partitioner) Ensure(ctx context.Context, db *bun.DB, table string, _ time.Time, interval time.Duration) error {
	if interval <= 0 {
		return fmt.Errorf("%w: partition interval %v is not positive", storage.ErrInvalidConfig, interval)
	}
	pt, err := resolveTable(ctx, db, table)
	if err != nil {
		return err
	}
	if pt.interval.months != 0 || pt.interval.fixed != interval {
		return fmt.Errorf("%w: %s is interval-partitioned by %s, not %v", storage.ErrUnsupported, table, pt.interval.text, interval)
	}
	return nil
}

// Drop drops partition p of table and every row in it; global indexes are
// kept usable. p must name a listed partition of table with p's bounds.
func (partitioner) Drop(ctx context.Context, db *bun.DB, table string, p storage.Partition) error {
	pt, err := resolveTable(ctx, db, table)
	if err != nil {
		return err
	}
	for _, l := range pt.partitions {
		if l.Name != p.Name {
			continue
		}
		if !l.Start.Equal(p.Start) || !l.End.Equal(p.End) {
			return fmt.Errorf("partition %s of %s is [%v, %v), not [%v, %v)",
				p.Name, table, l.Start.UTC(), l.End.UTC(), p.Start.UTC(), p.End.UTC())
		}
		if _, err := db.DB.ExecContext(ctx, "ALTER TABLE "+quoteIdent(table)+
			" DROP PARTITION "+quoteIdent(l.Name)+" UPDATE INDEXES"); err != nil {
			return fmt.Errorf("drop partition %s: %w", p.Name, err)
		}
		return nil
	}
	return fmt.Errorf("%s is not a partition of %s", p.Name, table)
}

// partitionedTable is an interval-partitioned table as the dictionary
// describes it.
type partitionedTable struct {
	interval intervalSpec
	// partitions are the bounded partitions, ordered by Start, in UTC.
	partitions []storage.Partition
}

// intervalSpec is a table's partition interval: a fixed duration
// (NUMTODSINTERVAL) or a number of months (NUMTOYMINTERVAL).
type intervalSpec struct {
	text   string
	fixed  time.Duration
	months int
}

// before returns the lower bound of the interval partition whose upper
// bound is high.
func (iv intervalSpec) before(high time.Time) time.Time {
	if iv.months != 0 {
		return high.AddDate(0, -iv.months, 0)
	}
	return high.Add(-iv.fixed)
}

// intervalRE matches the INTERVAL text of USER_PART_TABLES:
// NUMTODSINTERVAL(n, 'unit'), NUMTOYMINTERVAL(n, 'unit') or an INTERVAL
// literal.
var intervalRE = regexp.MustCompile(`(?i)^\s*(?:NUMTO(?:DS|YM)INTERVAL\s*\(\s*(\d+)\s*,\s*'(\w+)'\s*\)|INTERVAL\s*'(\d+)'\s*(\w+))\s*$`)

// parseInterval parses the INTERVAL text of USER_PART_TABLES.
func parseInterval(text string) (intervalSpec, error) {
	m := intervalRE.FindStringSubmatch(text)
	if m == nil {
		return intervalSpec{}, fmt.Errorf("%w: partition interval %q", storage.ErrUnsupported, text)
	}
	num, unit := m[1], m[2]
	if num == "" {
		num, unit = m[3], m[4]
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return intervalSpec{}, fmt.Errorf("%w: partition interval %q", storage.ErrUnsupported, text)
	}
	iv := intervalSpec{text: text}
	switch strings.ToUpper(unit) {
	case "SECOND":
		iv.fixed = time.Duration(n) * time.Second
	case "MINUTE":
		iv.fixed = time.Duration(n) * time.Minute
	case "HOUR":
		iv.fixed = time.Duration(n) * time.Hour
	case "DAY":
		iv.fixed = time.Duration(n) * 24 * time.Hour
	case "MONTH":
		iv.months = n
	case "YEAR":
		iv.months = 12 * n
	default:
		return intervalSpec{}, fmt.Errorf("%w: partition interval %q", storage.ErrUnsupported, text)
	}
	return iv, nil
}

// resolveTable reads how table is partitioned. A table that is not
// partitioned returns an error wrapping storage.ErrUnavailable; one that is
// not range-partitioned with an interval returns an error wrapping
// storage.ErrUnsupported.
func resolveTable(ctx context.Context, db *bun.DB, table string) (partitionedTable, error) {
	if err := validIdents(table); err != nil {
		return partitionedTable{}, err
	}
	var n int64
	if err := db.DB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM user_tables WHERE table_name = :1 AND dropped = 'NO'", table).Scan(&n); err != nil {
		return partitionedTable{}, fmt.Errorf("look up %s: %w", table, err)
	}
	if n == 0 {
		return partitionedTable{}, fmt.Errorf("table %s does not exist", table)
	}

	var kind string
	var interval sql.NullString
	err := db.DB.QueryRowContext(ctx,
		"SELECT partitioning_type, interval FROM user_part_tables WHERE table_name = :1", table).Scan(&kind, &interval)
	if errors.Is(err, sql.ErrNoRows) {
		return partitionedTable{}, fmt.Errorf("%w: %s is not partitioned", storage.ErrUnavailable, table)
	}
	if err != nil {
		return partitionedTable{}, fmt.Errorf("look up partitioning of %s: %w", table, err)
	}
	if kind != "RANGE" || !interval.Valid {
		return partitionedTable{}, fmt.Errorf("%w: %s is %s-partitioned without an interval", storage.ErrUnsupported, table, kind)
	}
	iv, err := parseInterval(interval.String)
	if err != nil {
		return partitionedTable{}, fmt.Errorf("partitioning of %s: %w", table, err)
	}
	parts, err := listPartitions(ctx, db, table, iv)
	if err != nil {
		return partitionedTable{}, err
	}
	return partitionedTable{interval: iv, partitions: parts}, nil
}

// listPartitions reads the partitions of table in position order and
// returns the bounded ones. A partition's upper bound is its high value; the
// lower bound of a range partition is the previous partition's high value,
// and that of an interval partition is its high value less the interval
// (interval partitions need not be adjacent).
func listPartitions(ctx context.Context, db *bun.DB, table string, iv intervalSpec) (parts []storage.Partition, err error) {
	rows, err := db.DB.QueryContext(ctx,
		"SELECT partition_name, interval, high_value_json FROM user_tab_partitions "+
			"WHERE table_name = :1 ORDER BY partition_position", table)
	if err != nil {
		return nil, fmt.Errorf("list partitions of %s: %w", table, err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("list partitions of %s: %w", table, cerr)
		}
	}()

	var prev *time.Time
	for rows.Next() {
		var name, isInterval string
		var highJSON []byte
		if err := rows.Scan(&name, &isInterval, &highJSON); err != nil {
			return nil, fmt.Errorf("list partitions of %s: %w", table, err)
		}
		high, bounded, err := parseHighValue(highJSON)
		if err != nil {
			return nil, fmt.Errorf("partition %s of %s: %w", name, table, err)
		}
		if !bounded {
			prev = nil
			continue
		}
		var start time.Time
		switch {
		case isInterval == "YES":
			start = iv.before(high)
			if prev != nil && prev.After(start) {
				start = *prev
			}
		case prev != nil:
			start = *prev
		}
		if isInterval == "YES" || prev != nil {
			if err := validIdents(name); err != nil {
				return nil, fmt.Errorf("partition of %s: %w", table, err)
			}
			parts = append(parts, storage.Partition{Name: name, Start: start, End: high})
		}
		prev = &high
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list partitions of %s: %w", table, err)
	}
	return parts, nil
}

// highValueLayouts are the forms HIGH_VALUE_JSON gives a TIMESTAMP or DATE
// bound in.
var highValueLayouts = []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05", "2006-01-02"}

// parseHighValue parses a partition's HIGH_VALUE_JSON, {"high_value":
// "<instant>"}, as a UTC instant. MAXVALUE, or no value, is no upper bound.
func parseHighValue(b []byte) (time.Time, bool, error) {
	if len(b) == 0 {
		return time.Time{}, false, nil
	}
	var v struct {
		HighValue *string `json:"high_value"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return time.Time{}, false, fmt.Errorf("high value %s: %w", b, err)
	}
	if v.HighValue == nil || strings.EqualFold(*v.HighValue, "MAXVALUE") {
		return time.Time{}, false, nil
	}
	for _, layout := range highValueLayouts {
		if t, err := time.Parse(layout, *v.HighValue); err == nil {
			return t.UTC(), true, nil
		}
	}
	return time.Time{}, false, fmt.Errorf("%w: high value %s is not an instant", storage.ErrUnsupported, b)
}
