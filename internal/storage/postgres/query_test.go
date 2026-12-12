package postgres_test

// ASSUMPTIONS:
// - pgTarget(name, s) and TestMain already exist in core_test.go (package postgres_test) and are reused, not redeclared.
// - pgTarget returns a storagetest.Target built from s.Config() and pgCreateTimeTable.
// - pgtest.Start(t, opts) returns the started *pgtest.Server and skips the test with a reason when binaries are missing.
// - The TimescaleDB target name "postgres-timescaledb" is only a label for subtest output.

import (
	"testing"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/postgres/pgtest"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagetest"
)

func TestQueriesPostgres(t *testing.T) {
	s := pgtest.Start(t, pgtest.Options{TimescaleDB: false})
	storagetest.RunQueries(t, pgTarget("postgres", s))
}

func TestQueriesPostgresTimescaleDB(t *testing.T) {
	s := pgtest.Start(t, pgtest.Options{TimescaleDB: true})
	storagetest.RunQueries(t, pgTarget("postgres-timescaledb", s))
}
