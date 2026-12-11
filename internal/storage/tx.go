package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock"
	"github.com/uptrace/bun"
)

// defaultPurgeBatch is the batch size Purge uses when PurgeOptions.BatchSize
// is 0 (ADR-0013).
const defaultPurgeBatch = 100000

// TxOptions configures one transaction run by InTx. A non-empty User is
// named to the database for this transaction only; ReadOnly is passed to
// BeginTx.
type TxOptions struct {
	User     string
	ReadOnly bool
}

// Tx is one transaction on a dedicated connection, valid only inside the
// function passed to InTx.
type Tx struct {
	tx      bun.Tx
	conn    bun.Conn // the connection tx was begun on
	dialect Dialect
	driver  Driver
}

// PurgeOptions configures a batched purge of rows whose Column is older
// than Cutoff. BatchSize 0 means the default (100000); PauseEvery 0 means
// never pause; a nil Clock means the real clock.
type PurgeOptions struct {
	Table, Column string
	Cutoff        time.Time
	BatchSize     int
	PauseEvery    int
	Pause         time.Duration
	Clock         clock.Clock
}

// InTx runs fn in one transaction on a dedicated connection. A nil return
// commits; an error rolls back and is returned (a rollback error is joined
// to it); a panic rolls back and is re-raised with the same value. When
// opts.User is set, the driver's SetUser runs before fn and its ResetUser
// runs on the same connection afterwards, whatever the outcome; a
// connection whose reset fails is discarded rather than returned to the
// pool, and the transaction's outcome is unchanged.
func (db *DB) InTx(ctx context.Context, opts TxOptions, fn func(tx *Tx) error) error {
	conn, err := db.bun.Conn(ctx)
	if err != nil {
		return fmt.Errorf("storage: begin: %w", err)
	}
	defer db.release(ctx, conn, opts.User != "")

	btx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: opts.ReadOnly})
	if err != nil {
		return fmt.Errorf("storage: begin: %w", err)
	}
	// done is set once fn returns (or InTx returns before calling it). If
	// fn panics or calls runtime.Goexit (as t.FailNow does), done stays
	// false and the transaction is rolled back here, before the deferred
	// release closes the connection, which would otherwise wait forever on
	// the open transaction.
	done := false
	defer func() {
		p := recover()
		if p != nil || !done {
			// The panic is re-raised (or the goroutine is exiting); a
			// rollback error has nowhere to go.
			_ = btx.Rollback()
		}
		if p != nil {
			panic(p)
		}
	}()

	if opts.User != "" {
		if err := db.driver.SetUser(ctx, btx, opts.User); err != nil {
			done = true
			return rollback(btx, fmt.Errorf("storage: set user: %w", err))
		}
	}
	err = fn(&Tx{tx: btx, conn: conn, dialect: db.Dialect(), driver: db.driver})
	done = true
	if err != nil {
		return rollback(btx, err)
	}
	if err := btx.Commit(); err != nil {
		return fmt.Errorf("storage: commit: %w", err)
	}
	return nil
}

// rollback rolls btx back and joins any rollback error to err without
// replacing it.
func rollback(btx bun.Tx, err error) error {
	if rerr := btx.Rollback(); rerr != nil {
		return errors.Join(err, fmt.Errorf("storage: rollback: %w", rerr))
	}
	return err
}

// release returns conn to the pool. When reset is set the driver's
// ResetUser runs first; if it fails the connection is marked bad, which
// makes database/sql close it instead of pooling it, so a user set for one
// transaction never reaches another.
func (db *DB) release(ctx context.Context, conn bun.Conn, reset bool) {
	if reset {
		if err := db.driver.ResetUser(ctx, conn); err != nil {
			// Raw returns driver.ErrBadConn by design; database/sql
			// closes the connection as it releases it.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			return
		}
	}
	// Close only returns the connection to the pool; its one error,
	// sql.ErrConnDone, means the connection is already released.
	_ = conn.Close()
}

// Bun returns the transaction's Bun handle; queries built on it run in the
// transaction.
func (tx *Tx) Bun() bun.Tx { return tx.tx }

// Dialect returns the engine's Dialect.
func (tx *Tx) Dialect() Dialect { return tx.dialect }

// Upsert writes model - a pointer to one Bun model or to a slice of them -
// in the transaction: a row whose key columns match no existing row is
// inserted, and an existing row has every non-key column updated. key names
// the conflict columns by their SQL names. An empty key, or a key name that
// is not a valid identifier, returns an error wrapping ErrInvalidIdentifier
// and runs nothing; the engine rejects a key naming no column of the model
// the same way, before running anything.
func (tx *Tx) Upsert(ctx context.Context, model any, key ...string) error {
	if len(key) == 0 {
		return fmt.Errorf("storage: upsert: %w: empty key", ErrInvalidIdentifier)
	}
	if err := validIdentifiers("upsert key", key); err != nil {
		return err
	}
	if err := tx.driver.Upsert(ctx, tx.tx, model, key); err != nil {
		return fmt.Errorf("storage: upsert: %w", err)
	}
	return nil
}

// Purge deletes rows of opts.Table whose opts.Column is older than
// opts.Cutoff, one batch per transaction, until a batch deletes fewer rows
// than the batch size (ADR-0013). After every PauseEvery batches it waits
// Pause on opts.Clock. It returns the total deleted; a cancelled ctx or a
// failed batch stops it and returns the total so far with the error.
func (db *DB) Purge(ctx context.Context, opts PurgeOptions) (int64, error) {
	if err := ValidIdentifier(opts.Table); err != nil {
		return 0, fmt.Errorf("storage: purge table: %w", err)
	}
	if err := ValidIdentifier(opts.Column); err != nil {
		return 0, fmt.Errorf("storage: purge column: %w", err)
	}
	if opts.BatchSize < 0 {
		return 0, fmt.Errorf("%w: purge batch size %d is negative", ErrInvalidConfig, opts.BatchSize)
	}
	batch := opts.BatchSize
	if batch == 0 {
		batch = defaultPurgeBatch
	}
	query, err := db.Dialect().PurgeBatchSQL(opts.Table, opts.Column, batch)
	if err != nil {
		return 0, fmt.Errorf("storage: purge: %w", err)
	}
	clk := opts.Clock
	if clk == nil {
		clk = clock.Real()
	}
	cutoff := opts.Cutoff.UTC()

	var total int64
	for batches := 1; ; batches++ {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := db.execStatements(ctx, []string{query}, cutoff)
		if err != nil {
			return total, fmt.Errorf("storage: purge batch %d: %w", batches, err)
		}
		total += n
		if n < int64(batch) {
			return total, nil
		}
		if opts.PauseEvery > 0 && batches%opts.PauseEvery == 0 {
			if err := wait(ctx, clk, opts.Pause); err != nil {
				return total, err
			}
		}
	}
}

// execStatements runs stmts, each with args, in one transaction of their
// own and returns the total rows they affected. The statements go through
// the embedded *sql.Tx, so args are bound parameters, not text Bun formats
// into the query; it is how the facade runs the Dialect's ...SQL methods.
func (db *DB) execStatements(ctx context.Context, stmts []string, args ...any) (int64, error) {
	var total int64
	err := db.InTx(ctx, TxOptions{}, func(tx *Tx) error {
		for _, stmt := range stmts {
			res, err := tx.tx.Tx.ExecContext(ctx, stmt, args...)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			total += n
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

// wait blocks for d on clk; it returns ctx.Err() if ctx ends first.
func wait(ctx context.Context, clk clock.Clock, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := clk.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C():
		return nil
	}
}
