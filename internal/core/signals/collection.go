package signals

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma-sdk/bus"
)

// ErrNoCollection is returned when a signal has no collection block.
var ErrNoCollection = errors.New("signals: no collection config")

// ErrInvalidCollection is returned when a collection block has a value of the wrong type.
var ErrInvalidCollection = errors.New("signals: invalid collection config")

// MethodHTTPPull is the collection method of the built-in MaxTime controller
// type: the same name the poller publishes as its Tsigma-Method header.
const MethodHTTPPull = bus.MethodHTTPPull

// MaxTime collection defaults, from the Python baseline's HTTPPullConfig.
// They are used only to build the built-in maxtime controller type.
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
	MethodID       string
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
		slog.String("method_id", c.MethodID),
	)
}

// Reason says why a signal is not pollable.
type Reason string

// Reasons a signal is not pollable.
const (
	ReasonDisabled              Reason = "disabled"
	ReasonNoControllerType      Reason = "no_controller_type"
	ReasonUnknownControllerType Reason = "unknown_controller_type"
	ReasonNoCollection          Reason = "no_collection"
	ReasonInvalidCollection     Reason = "invalid_collection"
	ReasonNoAddress             Reason = "no_address"
	ReasonBadTimezone           Reason = "bad_timezone"
	ReasonNoMethodID            Reason = "no_method_id"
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

// CollectionMethod returns the method named in sig's own collection block,
// or "" when the block or its method is absent or of the wrong type. It
// ignores controller-type defaults; use (*Store).CollectionMethod for the
// method of the effective block. It never fails, so it can name the method of
// a signal that is not pollable.
func CollectionMethod(sig Signal) string {
	block, ok := sig.Metadata["collection"].(map[string]any)
	if !ok {
		return ""
	}
	method, _ := block["method"].(string)
	return method
}

// ParseCollection parses sig's effective collection block (see
// EffectiveCollection), applying the store's poll interval, timeout and time
// zone defaults. MethodID is the block's "method_id" when it is a non-empty
// string, else the controller type's MethodID; it may be empty. A key absent from the effective block parses as its zero
// value; an empty method is ErrInvalidCollection.
func (s *Store) ParseCollection(sig Signal) (CollectionConfig, error) {
	block, err := s.EffectiveCollection(sig)
	if err != nil {
		return CollectionConfig{}, err
	}
	p := collectionParser{block: block}
	cfg := CollectionConfig{
		Method:         p.str("method", ""),
		Port:           p.integer("port", 0),
		UseTLS:         p.boolean("use_tls", false),
		Path:           p.str("path", ""),
		TimeoutSeconds: p.integer("timeout_seconds", int(s.pollTimeout/time.Second)),
		Decoder:        p.str("decoder", ""),
		Username:       p.str("username", ""),
		Password:       p.str("password", ""),
		SourceTimezone: p.str("source_timezone", s.defaultTimezone),
	}
	ct, err := s.ControllerType(sig.ControllerTypeID)
	if err != nil {
		return CollectionConfig{}, fmt.Errorf("signal %s: %w", sig.SignalID, err)
	}
	cfg.MethodID = p.str("method_id", "")
	if cfg.MethodID == "" {
		cfg.MethodID = ct.MethodID
	}
	cfg.PollInterval = s.pollInterval
	if secs := p.integer("poll_interval_seconds", 0); secs != 0 {
		cfg.PollInterval = time.Duration(secs) * time.Second
	}
	if p.err != nil {
		return CollectionConfig{}, fmt.Errorf("signal %s: %w", sig.SignalID, p.err)
	}
	if cfg.Method == "" {
		return CollectionConfig{}, fmt.Errorf("signal %s: empty method: %w", sig.SignalID, ErrInvalidCollection)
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
	case errors.Is(err, ErrNoControllerType):
		return CollectionConfig{}, ReasonNoControllerType
	case errors.Is(err, ErrUnknownControllerType):
		return CollectionConfig{}, ReasonUnknownControllerType
	case errors.Is(err, ErrNoCollection):
		return CollectionConfig{}, ReasonNoCollection
	case err != nil:
		return CollectionConfig{}, ReasonInvalidCollection
	}
	if !sig.IPAddress.IsValid() {
		return CollectionConfig{}, ReasonNoAddress
	}
	if !validTimezone(cfg.SourceTimezone) {
		return CollectionConfig{}, ReasonBadTimezone
	}
	if cfg.MethodID == "" {
		return CollectionConfig{}, ReasonNoMethodID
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
