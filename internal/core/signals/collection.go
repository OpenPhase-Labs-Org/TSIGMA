package signals

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"
)

// ErrNoCollection is returned when a signal has no collection block.
var ErrNoCollection = errors.New("signals: no collection config")

// ErrInvalidCollection is returned when a collection block has a value of the wrong type.
var ErrInvalidCollection = errors.New("signals: invalid collection config")

// MethodHTTPPull is the only pollable method in this slice (Q-Free MaxTime).
const MethodHTTPPull = "http_pull"

// http_pull defaults, from the Python baseline's HTTPPullConfig.
const (
	defaultHTTPPort = 80
	defaultHTTPPath = "/v1/asclog/xml/full"
)

// CollectionConfig is a parsed collection block. Host always comes from the
// signal's ip_address. Username and Password are empty unless set.
type CollectionConfig struct {
	Method         string
	Host           string
	Port           int
	UseTLS         bool
	Path           string
	TimeoutSeconds int
	Decoder        string
	Username       string
	Password       string
	PollInterval   time.Duration
	SourceTimezone string
}

// LogValue implements slog.LogValuer so the password is never logged.
func (c CollectionConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("method", c.Method),
		slog.String("host", c.Host),
		slog.Int("port", c.Port),
		slog.Bool("use_tls", c.UseTLS),
		slog.String("path", c.Path),
		slog.Int("timeout_seconds", c.TimeoutSeconds),
		slog.String("decoder", c.Decoder),
		slog.Bool("has_credentials", c.Username != "" || c.Password != ""),
		slog.Duration("poll_interval", c.PollInterval),
		slog.String("source_timezone", c.SourceTimezone),
	)
}

// Reason says why a signal is not pollable.
type Reason string

// Reasons a signal is not pollable.
const (
	ReasonDisabled          Reason = "disabled"
	ReasonNoCollection      Reason = "no_collection"
	ReasonInvalidCollection Reason = "invalid_collection"
	ReasonUnsupportedMethod Reason = "unsupported_method"
	ReasonNoAddress         Reason = "no_address"
	ReasonBadTimezone       Reason = "bad_timezone"
)

// Pollable is a signal with its parsed config.
type Pollable struct {
	Signal Signal
	Config CollectionConfig
}

// Unpollable is a signal skipped with a reason.
type Unpollable struct {
	SignalID string
	Reason   Reason
}

// CollectionMethod returns the method named in sig's collection block, or ""
// when the block or its method is absent or of the wrong type. Unlike
// ParseCollection it never fails, so it can name the method of a signal that
// is not pollable.
func CollectionMethod(sig Signal) string {
	block, ok := sig.Metadata["collection"].(map[string]any)
	if !ok {
		return ""
	}
	method, _ := block["method"].(string)
	return method
}

// ParseCollection parses metadata["collection"], applying the http_pull
// defaults and the store's poll interval and time zone defaults.
func (s *Store) ParseCollection(sig Signal) (CollectionConfig, error) {
	raw, ok := sig.Metadata["collection"]
	if !ok || raw == nil {
		return CollectionConfig{}, fmt.Errorf("signal %s: %w", sig.SignalID, ErrNoCollection)
	}
	block, ok := raw.(map[string]any)
	if !ok {
		return CollectionConfig{}, fmt.Errorf("signal %s: collection is %T, not an object: %w", sig.SignalID, raw, ErrInvalidCollection)
	}
	p := collectionParser{block: block}
	cfg := CollectionConfig{
		Method:         p.str("method", ""),
		Port:           p.integer("port", defaultHTTPPort),
		UseTLS:         p.boolean("use_tls", false),
		Path:           p.str("path", defaultHTTPPath),
		TimeoutSeconds: p.integer("timeout_seconds", int(s.pollTimeout/time.Second)),
		Decoder:        p.str("decoder", ""),
		Username:       p.str("username", ""),
		Password:       p.str("password", ""),
		SourceTimezone: p.str("source_timezone", s.defaultTimezone),
	}
	cfg.PollInterval = s.pollInterval
	if secs := p.integer("poll_interval_seconds", 0); secs != 0 {
		cfg.PollInterval = time.Duration(secs) * time.Second
	}
	if p.err != nil {
		return CollectionConfig{}, fmt.Errorf("signal %s: %w", sig.SignalID, p.err)
	}
	if cfg.PollInterval <= 0 {
		return CollectionConfig{}, fmt.Errorf("signal %s: poll_interval_seconds must be positive: %w", sig.SignalID, ErrInvalidCollection)
	}
	if sig.IPAddress.IsValid() {
		cfg.Host = sig.IPAddress.String()
	}
	return cfg, nil
}

// classify returns the parsed config, or the reason the signal is not pollable.
func (s *Store) classify(sig Signal) (CollectionConfig, Reason) {
	if !sig.Enabled {
		return CollectionConfig{}, ReasonDisabled
	}
	cfg, err := s.ParseCollection(sig)
	switch {
	case errors.Is(err, ErrNoCollection):
		return CollectionConfig{}, ReasonNoCollection
	case err != nil:
		return CollectionConfig{}, ReasonInvalidCollection
	}
	if cfg.Method != MethodHTTPPull {
		return CollectionConfig{}, ReasonUnsupportedMethod
	}
	if !sig.IPAddress.IsValid() {
		return CollectionConfig{}, ReasonNoAddress
	}
	if !validTimezone(cfg.SourceTimezone) {
		return CollectionConfig{}, ReasonBadTimezone
	}
	return cfg, ""
}

// validTimezone accepts IANA names only; the empty name and "Local" are
// host-dependent and rejected.
func validTimezone(name string) bool {
	if name == "" || name == "Local" {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

// collectionParser reads typed values from a decoded JSON object, keeping the
// first type error. A missing key or JSON null takes the default.
type collectionParser struct {
	block map[string]any
	err   error
}

func (p *collectionParser) lookup(key string) (any, bool) {
	v, ok := p.block[key]
	return v, ok && v != nil
}

func (p *collectionParser) fail(key string, v any, want string) {
	if p.err == nil {
		p.err = fmt.Errorf("%s is %T, want %s: %w", key, v, want, ErrInvalidCollection)
	}
}

func (p *collectionParser) str(key, def string) string {
	v, ok := p.lookup(key)
	if !ok {
		return def
	}
	s, ok := v.(string)
	if !ok {
		p.fail(key, v, "string")
		return def
	}
	return s
}

func (p *collectionParser) boolean(key string, def bool) bool {
	v, ok := p.lookup(key)
	if !ok {
		return def
	}
	b, ok := v.(bool)
	if !ok {
		p.fail(key, v, "boolean")
		return def
	}
	return b
}

func (p *collectionParser) integer(key string, def int) int {
	v, ok := p.lookup(key)
	if !ok {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		if n == math.Trunc(n) && n >= math.MinInt32 && n <= math.MaxInt32 {
			return int(n)
		}
	case json.Number:
		if i, err := n.Int64(); err == nil && i >= math.MinInt32 && i <= math.MaxInt32 {
			return int(i)
		}
	}
	p.fail(key, v, "integer")
	return def
}
