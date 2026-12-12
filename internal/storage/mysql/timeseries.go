package mysql

import (
	"context"
	"fmt"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// EnableTimeSeries checks spec and returns an error wrapping
// storage.ErrUnavailable: a time-series table is a TimescaleDB hypertable,
// which MySQL and MariaDB do not have. Nothing is changed.
func (d *Driver) EnableTimeSeries(_ context.Context, _ *bun.DB, spec storage.TimeSeriesSpec) error {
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
	return fmt.Errorf("%w: time series needs TimescaleDB, which %s does not have", storage.ErrUnavailable, d.dialect.engine)
}
