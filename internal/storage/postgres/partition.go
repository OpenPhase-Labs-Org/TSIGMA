package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// partitioner is the PostgreSQL storage.Partitioner. It is not built yet:
// every method returns an error wrapping storage.ErrUnsupported.
type partitioner struct{}

// List is not built yet.
func (partitioner) List(context.Context, *bun.DB, string) ([]storage.Partition, error) {
	return nil, fmt.Errorf("%w: postgres list partitions", storage.ErrUnsupported)
}

// Ensure is not built yet.
func (partitioner) Ensure(context.Context, *bun.DB, string, time.Time, time.Duration) error {
	return fmt.Errorf("%w: postgres ensure partition", storage.ErrUnsupported)
}

// Drop is not built yet.
func (partitioner) Drop(context.Context, *bun.DB, string, storage.Partition) error {
	return fmt.Errorf("%w: postgres drop partition", storage.ErrUnsupported)
}
