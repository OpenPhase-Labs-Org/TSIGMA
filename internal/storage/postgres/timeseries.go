package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// EnableTimeSeries makes spec.Table a TimescaleDB hypertable on
// spec.TimeColumn with chunks of spec.Chunk, enables native compression
// segmented by spec.SegmentBy and ordered by spec.OrderBy, and - when
// spec.CompressAfter is set - adds a compression policy, in one transaction
// with each step idempotent. Without the timescaledb extension it returns
// an error wrapping storage.ErrUnavailable and changes nothing. Compression
// settings are applied only while compression is not yet enabled:
// TimescaleDB rejects changing them once chunks are compressed.
func (d *Driver) EnableTimeSeries(ctx context.Context, db *bun.DB, spec storage.TimeSeriesSpec) error {
	if err := validIdents(spec.Table, spec.TimeColumn); err != nil {
		return err
	}
	if err := validIdents(spec.SegmentBy...); err != nil {
		return err
	}
	if err := validIdents(spec.OrderBy...); err != nil {
		return err
	}
	if spec.Chunk <= 0 {
		return fmt.Errorf("%w: time series chunk %v is not positive", storage.ErrInvalidConfig, spec.Chunk)
	}
	ts, err := hasTimescaleDB(ctx, db.DB)
	if err != nil {
		return err
	}
	if !ts {
		return fmt.Errorf("%w: time series needs the timescaledb extension", storage.ErrUnavailable)
	}
	return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.Tx.ExecContext(ctx,
			"SELECT create_hypertable(quote_ident($1::text)::regclass, "+
				"by_range($2::name, make_interval(secs => $3)), "+
				"if_not_exists => true, migrate_data => true)",
			spec.Table, spec.TimeColumn, spec.Chunk.Seconds())
		if err != nil {
			return fmt.Errorf("create hypertable %s: %w", spec.Table, err)
		}
		var compressed bool
		err = tx.Tx.QueryRowContext(ctx,
			"SELECT compression_enabled FROM timescaledb_information.hypertables "+
				"WHERE "+hypertableOf,
			spec.Table).Scan(&compressed)
		if err != nil {
			return fmt.Errorf("read compression of %s: %w", spec.Table, err)
		}
		if !compressed {
			if _, err := tx.Tx.ExecContext(ctx, compressSQL(spec)); err != nil {
				return fmt.Errorf("enable compression on %s: %w", spec.Table, err)
			}
		}
		if spec.CompressAfter > 0 {
			_, err := tx.Tx.ExecContext(ctx,
				"SELECT add_compression_policy(quote_ident($1::text)::regclass, "+
					"compress_after => make_interval(secs => $2), if_not_exists => true)",
				spec.Table, spec.CompressAfter.Seconds())
			if err != nil {
				return fmt.Errorf("add compression policy on %s: %w", spec.Table, err)
			}
		}
		return nil
	})
}

// compressSQL renders the ALTER TABLE that enables compression. The names
// were validated, so they are safe inside the option string literals.
func compressSQL(spec storage.TimeSeriesSpec) string {
	opts := []string{"timescaledb.compress"}
	if len(spec.SegmentBy) > 0 {
		opts = append(opts, "timescaledb.compress_segmentby = '"+strings.Join(spec.SegmentBy, ", ")+"'")
	}
	if len(spec.OrderBy) > 0 {
		opts = append(opts, "timescaledb.compress_orderby = '"+strings.Join(spec.OrderBy, ", ")+"'")
	}
	return "ALTER TABLE " + quoteIdent(spec.Table) + " SET (" + strings.Join(opts, ", ") + ")"
}
