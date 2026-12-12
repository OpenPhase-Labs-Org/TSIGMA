package storage_test

// ASSUMPTIONS:
//   - stSwapFake(t, e) returns the *storagetest.Fake it registered under engine e.
//   - stOpen(t, cfg) returns an opened *storage.DB (failing the test on error).
//   - stConfig(e) returns a valid storage.Config for engine e.
//   - Opening the DB begins no transaction, so Begins/Committed/RolledBack start at 0.
//     Statements recorded during Open are skipped by taking a baseline after Open.
//   - The fake's SetUser records a statement whose text contains "storagetest: set user" with
//     args [user]; ResetUser records one containing "storagetest: reset user".
//   - Purge runs each batch through the embedded *sql.Tx so the fake records Cutoff as the single
//     bound argument (Stmt.Args), not inlined into the query text.
//   - A negative BatchSize is rejected with an error wrapping storage.ErrInvalidConfig.
//   - Wrapped errors carry the "storage: " message prefix.
//   - *clocktest.Fake satisfies clock.Clock; PendingTimers() returns an int; Advance(d) fires
//     timers whose deadline is reached.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/clock/clocktest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagetest"
)

const (
	txSetUserText   = "storagetest: set user"
	txResetUserText = "storagetest: reset user"
	txWaitTimeout   = 5 * time.Second
)

var txCutoff = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// txOpenFake registers a fresh fake for Postgres, opens a DB over it and
// returns a function that reports the statements executed since Open.
func txOpenFake(t *testing.T) (*storage.DB, *storagetest.Fake, func() []storagetest.Stmt) {
	t.Helper()
	f := stSwapFake(t, storage.Postgres)
	db := stOpen(t, stConfig(storage.Postgres))
	base := len(f.Statements())
	since := func() []storagetest.Stmt {
		all := f.Statements()
		if len(all) < base {
			return nil
		}
		return all[base:]
	}
	return db, f, since
}

func txIndexOf(stmts []storagetest.Stmt, substr string) int {
	for i, s := range stmts {
		if strings.Contains(s.Query, substr) {
			return i
		}
	}
	return -1
}

func txWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(txWaitTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func txExec(ctx context.Context, tx *storage.Tx) error {
	_, err := tx.Bun().ExecContext(ctx, "SELECT 1")
	return err
}

func TestInTxCommitsWhenFnReturnsNil(t *testing.T) {
	db, f, _ := txOpenFake(t)
	called := false
	err := db.InTx(t.Context(), storage.TxOptions{}, func(tx *storage.Tx) error {
		called = true
		return nil
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}
	if !called {
		t.Fatal("fn was not called")
	}
	if got := f.Begins(); got != 1 {
		t.Errorf("Begins = %d, want 1", got)
	}
	if got := f.Committed(); got != 1 {
		t.Errorf("Committed = %d, want 1", got)
	}
	if got := f.RolledBack(); got != 0 {
		t.Errorf("RolledBack = %d, want 0", got)
	}
}

func TestInTxRollsBackAndReturnsFnError(t *testing.T) {
	db, f, _ := txOpenFake(t)
	fnErr := errors.New("fn failed")
	err := db.InTx(t.Context(), storage.TxOptions{}, func(tx *storage.Tx) error {
		return fnErr
	})
	if !errors.Is(err, fnErr) {
		t.Fatalf("InTx error = %v, want it to wrap %v", err, fnErr)
	}
	if got := f.RolledBack(); got != 1 {
		t.Errorf("RolledBack = %d, want 1", got)
	}
	if got := f.Committed(); got != 0 {
		t.Errorf("Committed = %d, want 0", got)
	}
}

func TestInTxJoinsRollbackErrorToFnError(t *testing.T) {
	db, f, _ := txOpenFake(t)
	fnErr := errors.New("fn failed")
	rbErr := errors.New("rollback failed")
	f.FailRollback(rbErr)
	err := db.InTx(t.Context(), storage.TxOptions{}, func(tx *storage.Tx) error {
		return fnErr
	})
	if !errors.Is(err, fnErr) {
		t.Errorf("InTx error = %v, want it to keep the fn error %v", err, fnErr)
	}
	if !errors.Is(err, rbErr) {
		t.Errorf("InTx error = %v, want it to join the rollback error %v", err, rbErr)
	}
	if got := f.Committed(); got != 0 {
		t.Errorf("Committed = %d, want 0", got)
	}
}

func TestInTxRollsBackAndRepanicsWithSameValue(t *testing.T) {
	db, f, _ := txOpenFake(t)
	sentinel := errors.New("panic value")
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = db.InTx(t.Context(), storage.TxOptions{}, func(tx *storage.Tx) error {
			panic(sentinel)
		})
	}()
	if recovered == nil {
		t.Fatal("InTx did not re-raise the panic")
	}
	if recovered != any(sentinel) {
		t.Errorf("recovered %v, want the original panic value %v", recovered, sentinel)
	}
	if got := f.RolledBack(); got != 1 {
		t.Errorf("RolledBack = %d, want 1", got)
	}
	if got := f.Committed(); got != 0 {
		t.Errorf("Committed = %d, want 0", got)
	}
}

func TestInTxWrapsCommitError(t *testing.T) {
	db, f, _ := txOpenFake(t)
	commitErr := errors.New("commit failed")
	f.FailCommit(commitErr)
	err := db.InTx(t.Context(), storage.TxOptions{}, func(tx *storage.Tx) error {
		return nil
	})
	if !errors.Is(err, commitErr) {
		t.Fatalf("InTx error = %v, want it to wrap %v", err, commitErr)
	}
	if !strings.HasPrefix(err.Error(), "storage: ") {
		t.Errorf("InTx error = %q, want the storage: prefix", err.Error())
	}
}

func TestInTxWrapsBeginErrorAndSkipsFn(t *testing.T) {
	db, f, _ := txOpenFake(t)
	beginErr := errors.New("begin failed")
	f.FailBegin(beginErr)
	called := false
	err := db.InTx(t.Context(), storage.TxOptions{}, func(tx *storage.Tx) error {
		called = true
		return nil
	})
	if !errors.Is(err, beginErr) {
		t.Fatalf("InTx error = %v, want it to wrap %v", err, beginErr)
	}
	if !strings.HasPrefix(err.Error(), "storage: ") {
		t.Errorf("InTx error = %q, want the storage: prefix", err.Error())
	}
	if called {
		t.Error("fn was called after a begin error")
	}
	if got := f.Committed(); got != 0 {
		t.Errorf("Committed = %d, want 0", got)
	}
}

func TestInTxSetsUserBeforeFn(t *testing.T) {
	db, _, since := txOpenFake(t)
	ctx := t.Context()
	err := db.InTx(ctx, storage.TxOptions{User: "alice"}, func(tx *storage.Tx) error {
		return txExec(ctx, tx)
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}
	stmts := since()
	setAt := txIndexOf(stmts, txSetUserText)
	fnAt := txIndexOf(stmts, "SELECT 1")
	if setAt < 0 {
		t.Fatalf("SetUser was not called; statements = %v", stmts)
	}
	if fnAt < 0 {
		t.Fatalf("fn statement not recorded; statements = %v", stmts)
	}
	if setAt > fnAt {
		t.Errorf("SetUser ran at %d, after fn's statement at %d", setAt, fnAt)
	}
	args := stmts[setAt].Args
	if len(args) != 1 || args[0] != any("alice") {
		t.Errorf("SetUser args = %v, want [alice]", args)
	}
}

func TestInTxEmptyUserSkipsSetUser(t *testing.T) {
	db, _, since := txOpenFake(t)
	ctx := t.Context()
	err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
		return txExec(ctx, tx)
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}
	if at := txIndexOf(since(), txSetUserText); at >= 0 {
		t.Errorf("SetUser was called with an empty User")
	}
}

func TestInTxSetUserErrorRollsBackAndSkipsFn(t *testing.T) {
	db, f, _ := txOpenFake(t)
	suErr := errors.New("set user failed")
	f.FailSetUser(suErr)
	called := false
	err := db.InTx(t.Context(), storage.TxOptions{User: "alice"}, func(tx *storage.Tx) error {
		called = true
		return nil
	})
	if !errors.Is(err, suErr) {
		t.Fatalf("InTx error = %v, want it to wrap %v", err, suErr)
	}
	if called {
		t.Error("fn was called after a SetUser error")
	}
	if got := f.RolledBack(); got != 1 {
		t.Errorf("RolledBack = %d, want 1", got)
	}
	if got := f.Committed(); got != 0 {
		t.Errorf("Committed = %d, want 0", got)
	}
}

func TestInTxResetsUserAfterEveryOutcome(t *testing.T) {
	fnErr := errors.New("fn failed")
	tests := []struct {
		name string
		fn   func(tx *storage.Tx) error
	}{
		{"commit", func(tx *storage.Tx) error { return nil }},
		{"rollback", func(tx *storage.Tx) error { return fnErr }},
		{"panic", func(tx *storage.Tx) error { panic("boom") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, f, since := txOpenFake(t)
			func() {
				defer func() { _ = recover() }()
				_ = db.InTx(t.Context(), storage.TxOptions{User: "alice"}, tc.fn)
			}()
			stmts := since()
			setAt := txIndexOf(stmts, txSetUserText)
			resetAt := txIndexOf(stmts, txResetUserText)
			if resetAt < 0 {
				t.Fatalf("ResetUser was not called; statements = %v", stmts)
			}
			if setAt < 0 || resetAt < setAt {
				t.Errorf("ResetUser at %d, SetUser at %d; want reset after set", resetAt, setAt)
			}
			if got := f.DiscardedConns(); got != 0 {
				t.Errorf("DiscardedConns = %d, want 0 when ResetUser succeeds", got)
			}
		})
	}
}

func TestInTxResetUserFailureDiscardsConnKeepsOutcome(t *testing.T) {
	t.Run("commit", func(t *testing.T) {
		db, f, _ := txOpenFake(t)
		f.FailResetUser(errors.New("reset failed"))
		err := db.InTx(t.Context(), storage.TxOptions{User: "alice"}, func(tx *storage.Tx) error {
			return nil
		})
		if err != nil {
			t.Fatalf("InTx error = %v, want nil (outcome unchanged)", err)
		}
		if got := f.Committed(); got != 1 {
			t.Errorf("Committed = %d, want 1", got)
		}
		if got := f.DiscardedConns(); got != 1 {
			t.Errorf("DiscardedConns = %d, want 1", got)
		}
	})
	t.Run("rollback", func(t *testing.T) {
		db, f, _ := txOpenFake(t)
		resetErr := errors.New("reset failed")
		f.FailResetUser(resetErr)
		fnErr := errors.New("fn failed")
		err := db.InTx(t.Context(), storage.TxOptions{User: "alice"}, func(tx *storage.Tx) error {
			return fnErr
		})
		if !errors.Is(err, fnErr) {
			t.Fatalf("InTx error = %v, want it to wrap %v", err, fnErr)
		}
		if errors.Is(err, resetErr) {
			t.Errorf("InTx error = %v, must not carry the ResetUser error", err)
		}
		if got := f.DiscardedConns(); got != 1 {
			t.Errorf("DiscardedConns = %d, want 1", got)
		}
	})
}

func TestInTxPassesReadOnly(t *testing.T) {
	for _, ro := range []bool{false, true} {
		db, f, _ := txOpenFake(t)
		err := db.InTx(t.Context(), storage.TxOptions{ReadOnly: ro}, func(tx *storage.Tx) error {
			return nil
		})
		if err != nil {
			t.Fatalf("ReadOnly=%v: InTx: %v", ro, err)
		}
		want := 0
		if ro {
			want = 1
		}
		if got := f.ReadOnlyBegins(); got != want {
			t.Errorf("ReadOnly=%v: ReadOnlyBegins = %d, want %d", ro, got, want)
		}
	}
}

func TestTxBunRunsInTransactionAndDialect(t *testing.T) {
	db, f, since := txOpenFake(t)
	ctx := t.Context()
	var engine storage.Engine
	err := db.InTx(ctx, storage.TxOptions{}, func(tx *storage.Tx) error {
		engine = tx.Dialect().Engine()
		return txExec(ctx, tx)
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}
	if want := db.Dialect().Engine(); engine != want {
		t.Errorf("tx.Dialect().Engine() = %q, want %q", engine, want)
	}
	if at := txIndexOf(since(), "SELECT 1"); at < 0 {
		t.Error("statement built on tx.Bun() was not executed")
	}
	if got := f.Committed(); got != 1 {
		t.Errorf("Committed = %d, want 1", got)
	}
}

func TestPurgeValidatesOptions(t *testing.T) {
	tests := []struct {
		name string
		opts storage.PurgeOptions
		want error
	}{
		{"bad table", storage.PurgeOptions{Table: "bad name", Column: "ts", Cutoff: txCutoff}, storage.ErrInvalidIdentifier},
		{"empty table", storage.PurgeOptions{Table: "", Column: "ts", Cutoff: txCutoff}, storage.ErrInvalidIdentifier},
		{"bad column", storage.PurgeOptions{Table: "events", Column: "ts;drop", Cutoff: txCutoff}, storage.ErrInvalidIdentifier},
		{"negative batch", storage.PurgeOptions{Table: "events", Column: "ts", Cutoff: txCutoff, BatchSize: -1}, storage.ErrInvalidConfig},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, f, since := txOpenFake(t)
			n, err := db.Purge(t.Context(), tc.opts)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Purge error = %v, want it to wrap %v", err, tc.want)
			}
			if n != 0 {
				t.Errorf("Purge deleted %d, want 0", n)
			}
			if got := len(since()); got != 0 {
				t.Errorf("Purge executed %d statements, want 0", got)
			}
			if got := f.Begins(); got != 0 {
				t.Errorf("Begins = %d, want 0", got)
			}
		})
	}
}

func TestPurgeDefaultBatchSizeAndCutoffArgument(t *testing.T) {
	db, f, since := txOpenFake(t)
	f.RowsAffected(3)
	n, err := db.Purge(t.Context(), storage.PurgeOptions{Table: "events", Column: "ts", Cutoff: txCutoff})
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if n != 3 {
		t.Errorf("Purge deleted %d, want 3", n)
	}
	wantSQL, err := f.Dialect().PurgeBatchSQL("events", "ts", 100000)
	if err != nil {
		t.Fatalf("PurgeBatchSQL: %v", err)
	}
	stmts := since()
	if len(stmts) != 1 {
		t.Fatalf("Purge executed %d statements, want 1: %v", len(stmts), stmts)
	}
	if stmts[0].Query != wantSQL {
		t.Errorf("Purge query = %q, want %q", stmts[0].Query, wantSQL)
	}
	if len(stmts[0].Args) != 1 {
		t.Fatalf("Purge args = %v, want exactly the cutoff", stmts[0].Args)
	}
	got, ok := stmts[0].Args[0].(time.Time)
	if !ok || !got.Equal(txCutoff) {
		t.Errorf("Purge arg = %v, want cutoff %v", stmts[0].Args[0], txCutoff)
	}
}

func TestPurgeLoopsUntilShortBatch(t *testing.T) {
	tests := []struct {
		name    string
		rows    []int64
		want    int64
		batches int
	}{
		{"short last batch", []int64{5, 5, 2}, 12, 3},
		{"empty last batch", []int64{5, 5, 0}, 10, 3},
		{"single short batch", []int64{4}, 4, 1},
		{"nothing to delete", []int64{0}, 0, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, f, since := txOpenFake(t)
			f.RowsAffected(tc.rows...)
			n, err := db.Purge(t.Context(), storage.PurgeOptions{
				Table: "events", Column: "ts", Cutoff: txCutoff, BatchSize: 5,
			})
			if err != nil {
				t.Fatalf("Purge: %v", err)
			}
			if n != tc.want {
				t.Errorf("Purge deleted %d, want %d", n, tc.want)
			}
			wantSQL, err := f.Dialect().PurgeBatchSQL("events", "ts", 5)
			if err != nil {
				t.Fatalf("PurgeBatchSQL: %v", err)
			}
			stmts := since()
			if len(stmts) != tc.batches {
				t.Fatalf("Purge executed %d statements, want %d", len(stmts), tc.batches)
			}
			for i, s := range stmts {
				if s.Query != wantSQL {
					t.Errorf("statement %d = %q, want %q", i, s.Query, wantSQL)
				}
			}
			if got := f.Begins(); got != tc.batches {
				t.Errorf("Begins = %d, want %d (one transaction per batch)", got, tc.batches)
			}
			if got := f.Committed(); got != tc.batches {
				t.Errorf("Committed = %d, want %d", got, tc.batches)
			}
		})
	}
}

type txPurgeResult struct {
	n   int64
	err error
}

func txStartPurge(ctx context.Context, db *storage.DB, opts storage.PurgeOptions) <-chan txPurgeResult {
	done := make(chan txPurgeResult, 1)
	go func() {
		n, err := db.Purge(ctx, opts)
		done <- txPurgeResult{n: n, err: err}
	}()
	return done
}

func txAwait(t *testing.T, done <-chan txPurgeResult) txPurgeResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(txWaitTimeout):
		t.Fatal("Purge did not return")
		return txPurgeResult{}
	}
}

func TestPurgePausesEveryNBatches(t *testing.T) {
	db, f, since := txOpenFake(t)
	clk := clocktest.NewFake()
	f.RowsAffected(5, 5, 1)
	done := txStartPurge(t.Context(), db, storage.PurgeOptions{
		Table: "events", Column: "ts", Cutoff: txCutoff, BatchSize: 5,
		PauseEvery: 2, Pause: time.Second, Clock: clk,
	})
	txWaitFor(t, "the pause timer", func() bool { return clk.PendingTimers() == 1 })
	if got := len(since()); got != 2 {
		t.Errorf("statements before the pause = %d, want 2", got)
	}
	clk.Advance(time.Second - time.Nanosecond)
	select {
	case r := <-done:
		t.Fatalf("Purge returned (%d, %v) before the pause elapsed", r.n, r.err)
	case <-time.After(20 * time.Millisecond):
	}
	if got := len(since()); got != 2 {
		t.Errorf("statements during the pause = %d, want 2", got)
	}
	clk.Advance(time.Nanosecond)
	r := txAwait(t, done)
	if r.err != nil {
		t.Fatalf("Purge: %v", r.err)
	}
	if r.n != 11 {
		t.Errorf("Purge deleted %d, want 11", r.n)
	}
	if got := len(since()); got != 3 {
		t.Errorf("statements = %d, want 3", got)
	}
}

func TestPurgePauseEveryZeroNeverPauses(t *testing.T) {
	db, f, _ := txOpenFake(t)
	clk := clocktest.NewFake()
	f.RowsAffected(5, 5, 1)
	done := txStartPurge(t.Context(), db, storage.PurgeOptions{
		Table: "events", Column: "ts", Cutoff: txCutoff, BatchSize: 5,
		PauseEvery: 0, Pause: time.Hour, Clock: clk,
	})
	r := txAwait(t, done)
	if r.err != nil {
		t.Fatalf("Purge: %v", r.err)
	}
	if r.n != 11 {
		t.Errorf("Purge deleted %d, want 11", r.n)
	}
}

func TestPurgeNilClockUsesRealClock(t *testing.T) {
	db, f, _ := txOpenFake(t)
	f.RowsAffected(5, 1)
	done := txStartPurge(t.Context(), db, storage.PurgeOptions{
		Table: "events", Column: "ts", Cutoff: txCutoff, BatchSize: 5,
		PauseEvery: 1, Pause: time.Millisecond,
	})
	r := txAwait(t, done)
	if r.err != nil {
		t.Fatalf("Purge: %v", r.err)
	}
	if r.n != 6 {
		t.Errorf("Purge deleted %d, want 6", r.n)
	}
}

func TestPurgeCancelDuringPauseReturnsTotalSoFar(t *testing.T) {
	db, f, since := txOpenFake(t)
	clk := clocktest.NewFake()
	f.RowsAffected(5, 5, 5, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := txStartPurge(ctx, db, storage.PurgeOptions{
		Table: "events", Column: "ts", Cutoff: txCutoff, BatchSize: 5,
		PauseEvery: 2, Pause: time.Second, Clock: clk,
	})
	txWaitFor(t, "the pause timer", func() bool { return clk.PendingTimers() == 1 })
	cancel()
	r := txAwait(t, done)
	if !errors.Is(r.err, context.Canceled) {
		t.Fatalf("Purge error = %v, want context.Canceled", r.err)
	}
	if r.n != 10 {
		t.Errorf("Purge deleted %d, want 10 (total so far)", r.n)
	}
	if got := len(since()); got != 2 {
		t.Errorf("statements = %d, want 2", got)
	}
}

func TestPurgeCancelledContextStops(t *testing.T) {
	db, f, _ := txOpenFake(t)
	f.RowsAffected(5, 5, 1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	n, err := db.Purge(ctx, storage.PurgeOptions{
		Table: "events", Column: "ts", Cutoff: txCutoff, BatchSize: 5,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Purge error = %v, want context.Canceled", err)
	}
	if n != 0 {
		t.Errorf("Purge deleted %d, want 0", n)
	}
	if got := f.Committed(); got != 0 {
		t.Errorf("Committed = %d, want 0", got)
	}
}

func TestPurgeBatchErrorStopsAndReturnsTotalSoFar(t *testing.T) {
	t.Run("first batch", func(t *testing.T) {
		db, f, since := txOpenFake(t)
		boom := errors.New("delete failed")
		f.FailExecMatching("DELETE", boom)
		n, err := db.Purge(t.Context(), storage.PurgeOptions{
			Table: "events", Column: "ts", Cutoff: txCutoff, BatchSize: 5,
		})
		if !errors.Is(err, boom) {
			t.Fatalf("Purge error = %v, want it to wrap %v", err, boom)
		}
		if !strings.HasPrefix(err.Error(), "storage: ") {
			t.Errorf("Purge error = %q, want the storage: prefix", err.Error())
		}
		if n != 0 {
			t.Errorf("Purge deleted %d, want 0", n)
		}
		if got := len(since()); got != 1 {
			t.Errorf("statements = %d, want 1 (stops after the failing batch)", got)
		}
		if got := f.Committed(); got != 0 {
			t.Errorf("Committed = %d, want 0", got)
		}
	})
	t.Run("later batch", func(t *testing.T) {
		db, f, since := txOpenFake(t)
		clk := clocktest.NewFake()
		boom := errors.New("delete failed")
		f.RowsAffected(5, 5, 5)
		done := txStartPurge(t.Context(), db, storage.PurgeOptions{
			Table: "events", Column: "ts", Cutoff: txCutoff, BatchSize: 5,
			PauseEvery: 1, Pause: time.Second, Clock: clk,
		})
		txWaitFor(t, "the pause timer", func() bool { return clk.PendingTimers() == 1 })
		f.FailExecMatching("DELETE", boom)
		clk.Advance(time.Second)
		r := txAwait(t, done)
		if !errors.Is(r.err, boom) {
			t.Fatalf("Purge error = %v, want it to wrap %v", r.err, boom)
		}
		if r.err == boom {
			t.Errorf("Purge returned the batch error unwrapped")
		}
		if r.n != 5 {
			t.Errorf("Purge deleted %d, want 5 (total so far)", r.n)
		}
		if got := len(since()); got != 2 {
			t.Errorf("statements = %d, want 2", got)
		}
		if got := f.Committed(); got != 1 {
			t.Errorf("Committed = %d, want 1", got)
		}
	})
}
