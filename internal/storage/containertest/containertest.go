// Package containertest starts throwaway database servers in podman
// containers for the storage engine conformance tests. One container is
// started per engine per test binary, on first use; Main (called from each
// engine package's TestMain) removes them, and the t.Cleanup of the test that
// started a container is the fallback when Main is not in use.
//
// With no podman on PATH, or with TSIGMA_SKIP_CONTAINERS=1, Start skips the
// test with the reason. A failed pull or start fails the test, and is
// remembered so later tests in the same binary fail without starting another
// container. Every container has a maximum lifetime of maxLifetime, enforced
// by podman, so it is removed even when the test binary dies before cleanup.
package containertest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// startAttempts bounds the retries when the chosen host port is taken
// between freePort and podman binding it.
const startAttempts = 3

// probeTimeout bounds one readiness probe.
const probeTimeout = 10 * time.Second

// logTail bounds how much container log is quoted in a start failure.
const logTail = 4000

// maxLifetime bounds how long podman keeps a container running, so a test
// binary that dies without cleanup (a go test -timeout panic skips Main's
// stopAll) does not leak it.
const maxLifetime = 30 * time.Minute

// spec is what starting one engine's container needs.
type spec struct {
	image         string
	containerPort int
	timeout       time.Duration
	user          string
	database      string
	params        map[string]string
	env           func(password string) []string
	// setup is run once, in order, as the admin user after the server is
	// ready.
	setup []string
}

func specFor(e storage.Engine) (spec, error) {
	switch e {
	case storage.MSSQL:
		return spec{
			image:         "mcr.microsoft.com/mssql/server:2025-latest",
			containerPort: 1433,
			timeout:       240 * time.Second,
			user:          "sa",
			database:      "master",
			params:        map[string]string{"TrustServerCertificate": "true"},
			env: func(pw string) []string {
				return []string{"ACCEPT_EULA=Y", "MSSQL_SA_PASSWORD=" + pw}
			},
		}, nil
	case storage.Oracle:
		return spec{
			image:         "docker.io/gvenzl/oracle-free:23.26.4-slim-faststart",
			containerPort: 1521,
			timeout:       300 * time.Second,
			// system, like sa and root on the other engines: a namespace is a
			// schema user, and only an administrator may create one.
			user:     "system",
			database: "FREEPDB1",
			env: func(pw string) []string {
				return []string{"ORACLE_PASSWORD=" + pw}
			},
			// system's default tablespace, SYSTEM, uses manual segment space
			// management, where Oracle refuses the native JSON type
			// (ORA-43853); USERS is automatic.
			setup: []string{"ALTER USER system DEFAULT TABLESPACE USERS"},
		}, nil
	case storage.MySQL:
		return spec{
			image:         "docker.io/library/mysql:9.7",
			containerPort: 3306,
			timeout:       120 * time.Second,
			user:          "root",
			database:      "tsigma",
			env: func(pw string) []string {
				return []string{"MYSQL_ROOT_PASSWORD=" + pw, "MYSQL_DATABASE=tsigma"}
			},
		}, nil
	case storage.MariaDB:
		return spec{
			image:         "docker.io/library/mariadb:12.3",
			containerPort: 3306,
			timeout:       120 * time.Second,
			user:          "root",
			database:      "tsigma",
			env: func(pw string) []string {
				return []string{"MARIADB_ROOT_PASSWORD=" + pw, "MARIADB_DATABASE=tsigma"}
			},
		}, nil
	default:
		return spec{}, fmt.Errorf("containertest: no container image for engine %q", e)
	}
}

// Container is one running throwaway database server.
type Container struct {
	engine  storage.Engine
	name    string
	cfg     storage.Config
	once    sync.Once
	stopErr error
}

var (
	mu         sync.Mutex
	running    = map[storage.Engine]*Container{}
	mainActive bool
	// failed remembers a start error per engine for the rest of the test
	// binary, so later tests do not start another container.
	failed = map[storage.Engine]error{}
)

// Start returns the container for engine e, starting it on first use in
// this test binary. It skips the test when podman is unavailable or
// TSIGMA_SKIP_CONTAINERS=1, and fails it when the container cannot start.
func Start(t testing.TB, e storage.Engine) *Container {
	t.Helper()
	if os.Getenv("TSIGMA_SKIP_CONTAINERS") == "1" {
		t.Skipf("containertest: TSIGMA_SKIP_CONTAINERS=1, not starting %s", e)
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skipf("containertest: podman not on PATH, not starting %s: %v", e, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if c, ok := running[e]; ok {
		return c
	}
	if err, ok := failed[e]; ok {
		t.Fatalf("containertest: start %s failed earlier in this test binary: %v", e, err)
	}
	c, err := start(e)
	if err != nil {
		failed[e] = err
		t.Fatalf("containertest: start %s: %v", e, err)
	}
	running[e] = c
	if !mainActive {
		t.Cleanup(func() {
			if err := c.Stop(); err != nil {
				t.Errorf("containertest: stop %s: %v", e, err)
			}
		})
	}
	return c
}

// Main runs the tests and then removes every container this binary started.
// Call it from an engine package's TestMain.
func Main(m *testing.M) {
	mu.Lock()
	mainActive = true
	mu.Unlock()

	code := m.Run()
	if err := stopAll(); err != nil {
		fmt.Fprintf(os.Stderr, "containertest: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// Config is the connection configuration for the container's server.
func (c *Container) Config() storage.Config {
	cfg := c.cfg
	if c.cfg.Params != nil {
		cfg.Params = make(map[string]string, len(c.cfg.Params))
		for k, v := range c.cfg.Params {
			cfg.Params[k] = v
		}
	}
	return cfg
}

// Name is the podman container name.
func (c *Container) Name() string { return c.name }

// Stop removes the container. It is idempotent.
func (c *Container) Stop() error {
	c.once.Do(func() {
		c.stopErr = remove(c.name)
		mu.Lock()
		if running[c.engine] == c {
			delete(running, c.engine)
		}
		mu.Unlock()
	})
	return c.stopErr
}

func stopAll() error {
	mu.Lock()
	cs := make([]*Container, 0, len(running))
	for _, c := range running {
		cs = append(cs, c)
	}
	mu.Unlock()

	var errs []error
	for _, c := range cs {
		if err := c.Stop(); err != nil {
			errs = append(errs, fmt.Errorf("stop %s: %w", c.engine, err))
		}
	}
	return errors.Join(errs...)
}

func start(e storage.Engine) (*Container, error) {
	s, err := specFor(e)
	if err != nil {
		return nil, err
	}
	pwHex, err := randomHex(12)
	if err != nil {
		return nil, fmt.Errorf("generate password: %w", err)
	}
	// Starts with an upper-case letter and mixes cases and digits, which
	// satisfies the SQL Server and Oracle password rules.
	password := "Ts9" + pwHex
	suffix, err := randomHex(4)
	if err != nil {
		return nil, fmt.Errorf("generate container name: %w", err)
	}
	name := fmt.Sprintf("tsigma-storagetest-%s-%s", e, suffix)

	for attempt := 1; attempt <= startAttempts; attempt++ {
		port, err := freePort()
		if err != nil {
			return nil, err
		}
		out, err := runCmd("podman", runArgs(s, name, port, password)...)
		if err != nil {
			if portRace(out) && attempt < startAttempts {
				if rmErr := remove(name); rmErr != nil {
					return nil, rmErr
				}
				continue
			}
			return nil, fmt.Errorf("podman run %s: %w: %s", s.image, err, out)
		}

		var params map[string]string
		if s.params != nil {
			params = make(map[string]string, len(s.params))
			for k, v := range s.params {
				params[k] = v
			}
		}
		c := &Container{
			engine: e,
			name:   name,
			cfg: storage.Config{
				Engine:   e,
				Host:     "127.0.0.1",
				Port:     port,
				User:     s.user,
				Password: password,
				Database: s.database,
				Params:   params,
			},
		}
		if err := waitReady(c.cfg, s.timeout); err != nil {
			logs := containerLogs(name)
			rmErr := remove(name)
			return nil, errors.Join(
				fmt.Errorf("%s not ready after %s: %w\n%s", s.image, s.timeout, err, logs),
				rmErr,
			)
		}
		if err := runSetup(c.cfg, s.setup); err != nil {
			return nil, errors.Join(fmt.Errorf("%s setup: %w", s.image, err), remove(name))
		}
		return c, nil
	}
	return nil, fmt.Errorf("no free host port after %d attempts", startAttempts)
}

// waitReady polls until the server accepts a connection and answers a
// trivial query, or the timeout passes.
func waitReady(cfg storage.Config, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		err := probe(ctx, cfg)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("last probe error: %w", err)
		}
		time.Sleep(time.Second)
	}
}

func probe(ctx context.Context, cfg storage.Config) error {
	db, err := storage.Open(ctx, cfg)
	if err != nil {
		return err
	}
	pingErr := db.Ping(ctx)
	closeErr := db.Close()
	return errors.Join(pingErr, closeErr)
}

// runSetup runs stmts in order on a fresh connection as cfg's user.
func runSetup(cfg storage.Config, stmts []string) error {
	if len(stmts) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := storage.Open(ctx, cfg)
	if err != nil {
		return err
	}
	var execErr error
	for _, stmt := range stmts {
		if _, err := db.Bun().ExecContext(ctx, stmt); err != nil {
			execErr = fmt.Errorf("%s: %w", stmt, err)
			break
		}
	}
	return errors.Join(execErr, db.Close())
}

func containerLogs(name string) string {
	out, err := runCmd("podman", "logs", name)
	if err != nil {
		return fmt.Sprintf("(podman logs %s: %v: %s)", name, err, out)
	}
	if len(out) > logTail {
		out = out[len(out)-logTail:]
	}
	return out
}

func remove(name string) error {
	out, err := runCmd("podman", "rm", "-f", "-t", "0", "--ignore", name)
	if err != nil {
		return fmt.Errorf("podman rm %s: %w: %s", name, err, out)
	}
	return nil
}

func portRace(out string) bool {
	return strings.Contains(out, "address already in use")
}

// runArgs builds the podman run arguments for one container of spec s.
// --timeout makes podman kill the container after maxLifetime, and --rm then
// removes it.
func runArgs(s spec, name string, port int, password string) []string {
	args := []string{"run", "-d", "--rm", "--name", name,
		"-p", fmt.Sprintf("127.0.0.1:%d:%d", port, s.containerPort)}
	for _, kv := range s.env(password) {
		args = append(args, "-e", kv)
	}
	return append(args, "--timeout", fmt.Sprint(int(maxLifetime.Seconds())), s.image)
}

// runCmd runs a command and returns its trimmed combined output. It is a
// variable so tests can replace it.
var runCmd = func(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// freePort asks the kernel for a free TCP port on 127.0.0.1.
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("free port: %w", err)
	}
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		closeErr := l.Close()
		return 0, errors.Join(fmt.Errorf("free port: unexpected address %v", l.Addr()), closeErr)
	}
	if err := l.Close(); err != nil {
		return 0, fmt.Errorf("free port: close listener: %w", err)
	}
	return addr.Port, nil
}
