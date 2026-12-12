// Package pgtest starts throwaway PostgreSQL clusters for tests: initdb into
// a test temp dir and pg_ctl start on a free 127.0.0.1 port. It never touches
// a cluster it did not create.
//
// It is a non-test package imported only by _test.go files.
package pgtest

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

const (
	// binEnv names the directory of the PostgreSQL binaries.
	binEnv = "TSIGMA_PG_BIN"
	// defaultBin is used when binEnv is not set.
	defaultBin = "/usr/pgsql-18/bin"
	// superuser is the initdb superuser.
	superuser = "tsigma"
	// database is the database Config names.
	database = "postgres"
	// startAttempts bounds retries when the chosen free port is taken
	// before the server binds it.
	startAttempts = 3
	// maxSocketDir keeps the Unix socket path under the 107-byte limit,
	// leaving room for "/.s.PGSQL.65535".
	maxSocketDir = 90
	// setupTimeout bounds CREATE EXTENSION.
	setupTimeout = 30 * time.Second
)

// Options selects how a throwaway cluster is started.
type Options struct {
	// TimescaleDB preloads the timescaledb library and creates the
	// extension in the database.
	TimescaleDB bool
}

// Server is one throwaway PostgreSQL cluster.
type Server struct {
	t       testing.TB
	bin     string
	data    string
	port    int
	once    sync.Once
	started bool
}

// Start initialises and starts a throwaway cluster for t and stops it when
// t ends. It skips t when no PostgreSQL binaries are found and fails t when
// the cluster cannot start.
func Start(t testing.TB, opts Options) *Server {
	t.Helper()
	bin := os.Getenv(binEnv)
	if bin == "" {
		bin = defaultBin
	}
	if _, err := os.Stat(filepath.Join(bin, "initdb")); err != nil {
		t.Skipf("pgtest: no PostgreSQL binaries at %s", bin)
	}

	root := t.TempDir()
	s := &Server{t: t, bin: bin, data: filepath.Join(root, "data")}
	if out, err := s.run("initdb", "-D", s.data, "-U", superuser, "--auth=trust", "-E", "UTF8", "--no-locale"); err != nil {
		t.Fatalf("pgtest: initdb: %v\n%s", err, out)
	}
	sock, err := socketDir(t, root)
	if err != nil {
		t.Fatalf("pgtest: socket dir: %v", err)
	}

	var lastErr error
	for attempt := 0; attempt < startAttempts && !s.started; attempt++ {
		lastErr = s.startOnce(root, sock, opts)
	}
	if !s.started {
		t.Fatalf("pgtest: start: %v", lastErr)
	}
	t.Cleanup(s.Stop)

	if opts.TimescaleDB {
		if err := s.createTimescaleDB(); err != nil {
			s.Stop()
			t.Fatalf("pgtest: create extension timescaledb: %v", err)
		}
	}
	return s
}

// socketDir returns root when a socket path under it fits the Unix socket
// limit, otherwise a short directory under /tmp removed at cleanup.
func socketDir(t testing.TB, root string) (string, error) {
	if len(root) <= maxSocketDir {
		return root, nil
	}
	dir, err := os.MkdirTemp("/tmp", "pgtest")
	if err != nil {
		return "", err
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("pgtest: remove socket dir: %v", err)
		}
	})
	return dir, nil
}

// startOnce runs pg_ctl start on a free port. It records the port and
// marks the server started on success.
func (s *Server) startOnce(root, sock string, opts Options) error {
	port, err := freePort()
	if err != nil {
		return err
	}
	pgOpts := fmt.Sprintf("-p %d -k %s -c listen_addresses=127.0.0.1 -c fsync=off", port, sock)
	if opts.TimescaleDB {
		pgOpts += " -c shared_preload_libraries=timescaledb -c timescaledb.telemetry_level=off"
	}
	logFile := filepath.Join(root, "log")
	out, err := s.run("pg_ctl", "-D", s.data, "-w", "-l", logFile, "-o", pgOpts, "start")
	if err != nil {
		serverLog, rerr := os.ReadFile(logFile)
		if rerr != nil {
			return fmt.Errorf("pg_ctl start: %w\n%s(read log: %v)", err, out, rerr)
		}
		return fmt.Errorf("pg_ctl start: %w\n%s%s", err, out, serverLog)
	}
	s.port = port
	s.started = true
	return nil
}

// freePort returns a TCP port on 127.0.0.1 that was free a moment ago.
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		return 0, err
	}
	return port, nil
}

// run runs one PostgreSQL binary and returns its combined output.
func (s *Server) run(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(filepath.Join(s.bin, name), args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err
}

// createTimescaleDB creates the timescaledb extension in the database.
func (s *Server) createTimescaleDB() error {
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, fmt.Sprintf(
		"host=127.0.0.1 port=%d user=%s dbname=%s sslmode=disable", s.port, superuser, database))
	if err != nil {
		return err
	}
	_, execErr := conn.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS timescaledb")
	if err := conn.Close(ctx); err != nil && execErr == nil {
		return err
	}
	return execErr
}

// Config returns the storage.Config that reaches the cluster as its
// superuser.
func (s *Server) Config() storage.Config {
	return storage.Config{
		Engine:   storage.Postgres,
		Host:     "127.0.0.1",
		Port:     s.port,
		User:     superuser,
		Database: database,
		Params:   map[string]string{"sslmode": "disable"},
	}
}

// Stop stops the cluster (pg_ctl stop -m fast) and waits for it. It is safe
// to call more than once; tests call it mid-test to make the server
// unreachable.
func (s *Server) Stop() {
	s.once.Do(func() {
		if out, err := s.run("pg_ctl", "-D", s.data, "-w", "-m", "fast", "stop"); err != nil {
			s.t.Errorf("pgtest: pg_ctl stop: %v\n%s", err, out)
		}
	})
}
