package storage

import (
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// redacted replaces a set password wherever the config is rendered.
const redacted = "REDACTED"

// maxPort is the largest TCP port.
const maxPort = 65535

// defaultMaxOpenConns is the pool's max open connections when
// Config.MaxOpenConns is 0.
const defaultMaxOpenConns = 10

// defaultConnMaxLifetime is the pool's max connection lifetime when
// Config.ConnMaxLifetime is 0.
const defaultConnMaxLifetime = 30 * time.Minute

// defaultPorts is each engine's port when Config.Port is 0.
var defaultPorts = map[Engine]int{
	Postgres: 5432,
	MSSQL:    1433,
	Oracle:   1521,
	MySQL:    3306,
	MariaDB:  3306,
}

// known reports whether e is one of the supported engines.
func (e Engine) known() bool {
	_, ok := defaultPorts[e]
	return ok
}

// Config describes one database connection. Port 0 means the engine's
// default port. MaxOpenConns 0 means 10 open connections; MaxIdleConns 0
// means the effective MaxOpenConns. ConnMaxLifetime 0 means 30 minutes;
// a negative ConnMaxLifetime is left as given.
type Config struct {
	Engine                     Engine
	Host                       string
	Port                       int
	User, Password             string
	Database, Namespace        string
	MaxOpenConns, MaxIdleConns int
	ConnMaxLifetime            time.Duration
	Params                     map[string]string
}

// Validate reports whether the config is usable. Each failure wraps
// ErrInvalidConfig and names the field; none contains the password.
func (c Config) Validate() error {
	switch {
	case c.Engine == "":
		return fmt.Errorf("%w: empty engine", ErrInvalidConfig)
	case !c.Engine.known():
		return fmt.Errorf("%w: unknown engine %q", ErrInvalidConfig, string(c.Engine))
	case c.Host == "":
		return fmt.Errorf("%w: empty host", ErrInvalidConfig)
	case c.User == "":
		return fmt.Errorf("%w: empty user", ErrInvalidConfig)
	case c.Database == "":
		return fmt.Errorf("%w: empty database", ErrInvalidConfig)
	case c.Port < 0 || c.Port > maxPort:
		return fmt.Errorf("%w: port %d out of range 0..%d", ErrInvalidConfig, c.Port, maxPort)
	}
	if c.Namespace != "" {
		if err := ValidIdentifier(c.Namespace); err != nil {
			return fmt.Errorf("%w: namespace: %w", ErrInvalidConfig, err)
		}
	}
	return nil
}

// withDefaults returns c with Port 0 replaced by the engine default,
// MaxOpenConns 0 by defaultMaxOpenConns, MaxIdleConns 0 by the
// effective MaxOpenConns and ConnMaxLifetime 0 by defaultConnMaxLifetime.
func (c Config) withDefaults() Config {
	if c.Port == 0 {
		c.Port = defaultPorts[c.Engine]
	}
	if c.MaxOpenConns == 0 {
		c.MaxOpenConns = defaultMaxOpenConns
	}
	if c.MaxIdleConns == 0 {
		c.MaxIdleConns = c.MaxOpenConns
	}
	if c.ConnMaxLifetime == 0 {
		c.ConnMaxLifetime = defaultConnMaxLifetime
	}
	return c
}

// redactedPassword is what String and LogValue show for the password.
func (c Config) redactedPassword() string {
	if c.Password == "" {
		return ""
	}
	return redacted
}

// attrs are the config's rendered fields, password redacted. String and
// LogValue both build on them so the two cannot drift.
func (c Config) attrs() []slog.Attr {
	return []slog.Attr{
		slog.String("engine", string(c.Engine)),
		slog.String("host", c.Host),
		slog.Int("port", c.Port),
		slog.String("user", c.User),
		slog.String("password", c.redactedPassword()),
		slog.String("database", c.Database),
		slog.String("namespace", c.Namespace),
		slog.Int("max_open_conns", c.MaxOpenConns),
		slog.Int("max_idle_conns", c.MaxIdleConns),
		slog.Duration("conn_max_lifetime", c.ConnMaxLifetime),
		slog.Int("params", len(c.Params)),
	}
}

// String renders the config without its password. Param values are not
// shown, since a driver parameter may carry a credential.
func (c Config) String() string {
	attrs := c.attrs()
	parts := make([]string, len(attrs))
	for i, a := range attrs {
		parts[i] = a.String()
	}
	return "storage.Config{" + strings.Join(parts, " ") + "}"
}

// LogValue implements slog.LogValuer so the password is never logged.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(c.attrs()...)
}
