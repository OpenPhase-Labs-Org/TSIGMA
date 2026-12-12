package storage_test

// ASSUMPTIONS:
// - storagetest.Fake.SetEngine takes a storage.Engine (f.SetEngine(storage.Postgres)), as stated in the brief.
// - A Goexit-ing InTx that never releases its connection blocks its goroutine, so the 5s done wait is the RED signal.

import (
	"runtime"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagetest"
)

const goexitTimeout = 5 * time.Second

// goexitOpen opens a DB backed by a fresh Fake with a single connection.
func goexitOpen(t *testing.T) (*storage.DB, *storagetest.Fake) {
	t.Helper()
	f := storagetest.NewFake()
	f.SetEngine(storage.Postgres)
	storagetest.Swap(t, storage.Postgres, f)
	cfg := storage.Config{Engine: storage.Postgres, Host: "h", Port: 1, User: "u", Database: "d", MaxOpenConns: 1}
	db, err := storage.Open(t.Context(), cfg)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})
	return db, f
}

// goexitRunInTx runs db.InTx in its own goroutine with a callback that calls
// runtime.Goexit. It waits up to 5s for the goroutine to finish and fails the
// test if any code after the InTx call ran in that goroutine.
func goexitRunInTx(t *testing.T, db *storage.DB, opts storage.TxOptions) {
	t.Helper()
	ctx := t.Context()
	done := make(chan struct{})
	after := make(chan error, 1)
	go func() {
		defer close(done)
		err := db.InTx(ctx, opts, func(tx *storage.Tx) error {
			runtime.Goexit()
			return nil
		})
		after <- err
	}()
	select {
	case <-done:
	case <-time.After(goexitTimeout):
		t.Fatal("goroutine running InTx with a Goexit callback did not finish within 5s")
	}
	select {
	case err := <-after:
		t.Errorf("code after InTx ran in the Goexit goroutine (Goexit was swallowed); InTx returned %v", err)
	default:
	}
}

// goexitCommitWithin runs a second InTx whose callback returns nil and
// returns its error, failing the test if it does not complete within 5s.
func goexitCommitWithin(t *testing.T, db *storage.DB, opts storage.TxOptions) error {
	t.Helper()
	ctx := t.Context()
	res := make(chan error, 1)
	go func() {
		res <- db.InTx(ctx, opts, func(tx *storage.Tx) error { return nil })
	}()
	select {
	case err := <-res:
		return err
	case <-time.After(goexitTimeout):
		t.Fatal("second InTx did not complete within 5s; the connection was not released")
	}
	return nil
}

func TestInTxGoexitRollsBackAndExitsGoroutine(t *testing.T) {
	db, f := goexitOpen(t)

	goexitRunInTx(t, db, storage.TxOptions{})

	if got := f.RolledBack(); got != 1 {
		t.Errorf("RolledBack() = %d, want 1", got)
	}
	if got := f.Committed(); got != 0 {
		t.Errorf("Committed() = %d, want 0", got)
	}
}

func TestInTxGoexitReleasesConnection(t *testing.T) {
	db, f := goexitOpen(t)

	goexitRunInTx(t, db, storage.TxOptions{})

	if err := goexitCommitWithin(t, db, storage.TxOptions{}); err != nil {
		t.Fatalf("second InTx: %v", err)
	}
	if got := f.Committed(); got != 1 {
		t.Errorf("Committed() = %d, want 1", got)
	}
	if got := f.RolledBack(); got != 1 {
		t.Errorf("RolledBack() = %d, want 1", got)
	}
}

func TestInTxGoexitWithUserRollsBackAndReleases(t *testing.T) {
	db, f := goexitOpen(t)
	opts := storage.TxOptions{User: "u"}

	goexitRunInTx(t, db, opts)

	if got := f.RolledBack(); got != 1 {
		t.Errorf("RolledBack() after Goexit = %d, want 1", got)
	}
	if got := f.Committed(); got != 0 {
		t.Errorf("Committed() after Goexit = %d, want 0", got)
	}

	if err := goexitCommitWithin(t, db, opts); err != nil {
		t.Fatalf("second InTx: %v", err)
	}
	if got := f.Committed(); got != 1 {
		t.Errorf("Committed() = %d, want 1", got)
	}
}
