package main

// ASSUMPTIONS:
// - pairFlag methods are reachable through *pairFlag (pointer method set covers value and pointer receivers).
// - Set splits with strings.Cut on the first "=", so "a=b=c" stores key "a" with value "b=c".
// - buildConfig leaves DefaultTimezone and NATSURL empty; main sets them afterwards.
// - coord import path is github.com/OpenPhase-Labs-Org/tsigma/internal/core/coord.

import (
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"

	coreapp "github.com/OpenPhase-Labs-Org/tsigma/internal/core/app"
	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/coord"
)

// pairFlag must be usable with flag.Var; this fails to compile if it is not.
var _ flag.Value = pairFlag{}

func TestPairFlagSetStoresKeyValue(t *testing.T) {
	p := pairFlag{}
	if err := p.Set("west-1=maxtime"); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}
	if err := p.Set("east-2=mccain"); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}
	want := map[string]string{"west-1": "maxtime", "east-2": "mccain"}
	if !reflect.DeepEqual(map[string]string(p), want) {
		t.Fatalf("pairFlag = %v, want %v", map[string]string(p), want)
	}
}

func TestPairFlagSetSplitsOnFirstEquals(t *testing.T) {
	p := pairFlag{}
	if err := p.Set("a=b=c"); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}
	if got := p["a"]; got != "b=c" {
		t.Fatalf("p[\"a\"] = %q, want %q", got, "b=c")
	}
	if len(p) != 1 {
		t.Fatalf("len(p) = %d, want 1", len(p))
	}
}

func TestPairFlagSetRejectsBadPair(t *testing.T) {
	cases := []struct {
		name  string
		value string
	}{
		{name: "empty", value: ""},
		{name: "no equals", value: "west-1"},
		{name: "empty key", value: "=maxtime"},
		{name: "empty value", value: "west-1="},
		{name: "only equals", value: "="},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := pairFlag{}
			err := p.Set(tc.value)
			if !errors.Is(err, errBadPair) {
				t.Fatalf("Set error = %v, want errBadPair", err)
			}
			if len(p) != 0 {
				t.Fatalf("len(p) = %d after rejected Set, want 0", len(p))
			}
		})
	}
}

func TestErrBadPairMessage(t *testing.T) {
	if got, want := errBadPair.Error(), "want <key>=<value>"; got != want {
		t.Fatalf("errBadPair = %q, want %q", got, want)
	}
}

func TestPairFlagSetRejectsDuplicateKey(t *testing.T) {
	p := pairFlag{}
	if err := p.Set("west-1=maxtime"); err != nil {
		t.Fatalf("first Set returned error: %v", err)
	}
	err := p.Set("west-1=mccain")
	if !errors.Is(err, errDuplicateKey) {
		t.Fatalf("second Set error = %v, want errDuplicateKey", err)
	}
	if got := p["west-1"]; got != "maxtime" {
		t.Fatalf("p[\"west-1\"] = %q after duplicate, want %q", got, "maxtime")
	}
}

func TestPairFlagSetRejectsDuplicateKeySameValue(t *testing.T) {
	p := pairFlag{}
	if err := p.Set("west-1=maxtime"); err != nil {
		t.Fatalf("first Set returned error: %v", err)
	}
	if err := p.Set("west-1=maxtime"); !errors.Is(err, errDuplicateKey) {
		t.Fatalf("second Set error = %v, want errDuplicateKey", err)
	}
}

func TestErrDuplicateKeyMessage(t *testing.T) {
	if got, want := errDuplicateKey.Error(), "key given twice"; got != want {
		t.Fatalf("errDuplicateKey = %q, want %q", got, want)
	}
}

func TestPairFlagStringReportsCountOnly(t *testing.T) {
	p := pairFlag{}
	if got, want := p.String(), "0 value(s)"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	if err := p.Set("inst-a=secret-token-a"); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}
	if err := p.Set("inst-b=secret-token-b"); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}
	got := p.String()
	if got != "2 value(s)" {
		t.Fatalf("String() = %q, want %q", got, "2 value(s)")
	}
	for _, s := range []string{"inst-a", "inst-b", "secret-token-a", "secret-token-b"} {
		if strings.Contains(got, s) {
			t.Fatal("String() leaks a key or value")
		}
	}
}

func TestPairFlagRepeatableOnFlagSet(t *testing.T) {
	fs := flag.NewFlagSet("tsigma", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	p := pairFlag{}
	fs.Var(&p, "type-method", "controller type id=method id")
	if err := fs.Parse([]string{"-type-method", "maxtime=maxtime", "-type-method", "mccain=mc-v1"}); err != nil {
		t.Fatalf("Parse returned error: %v", err)
	}
	want := map[string]string{"maxtime": "maxtime", "mccain": "mc-v1"}
	if !reflect.DeepEqual(map[string]string(p), want) {
		t.Fatalf("pairFlag = %v, want %v", map[string]string(p), want)
	}
}

func TestPairFlagFlagSetRejectsDuplicate(t *testing.T) {
	fs := flag.NewFlagSet("tsigma", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	p := pairFlag{}
	fs.Var(&p, "poller-method", "instance=method id")
	err := fs.Parse([]string{"-poller-method", "west-1=maxtime", "-poller-method", "west-1=maxtime"})
	if err == nil {
		t.Fatal("Parse accepted a repeated key, want error")
	}
}

func TestBuildConfigFillsMaps(t *testing.T) {
	tokens := map[string]string{"tok-a": "west-1", "tok-b": "east-2"}
	pollerMethods := map[string]string{"west-1": "maxtime", "east-2": "maxtime"}
	typeMethods := map[string]string{"maxtime": "maxtime"}

	var cfg coreapp.Config
	cfg, err := buildConfig(tokens, pollerMethods, typeMethods)
	if err != nil {
		t.Fatalf("buildConfig returned error: %v", err)
	}
	if !reflect.DeepEqual(cfg.Tokens, tokens) {
		t.Fatal("cfg.Tokens does not match the given token -> instance map")
	}
	if !reflect.DeepEqual(cfg.PollerMethods, pollerMethods) {
		t.Fatalf("cfg.PollerMethods = %v, want %v", cfg.PollerMethods, pollerMethods)
	}
	if !reflect.DeepEqual(cfg.TypeMethods, typeMethods) {
		t.Fatalf("cfg.TypeMethods = %v, want %v", cfg.TypeMethods, typeMethods)
	}
}

func TestBuildConfigLeavesOtherFieldsForMain(t *testing.T) {
	cfg, err := buildConfig(
		map[string]string{"tok-a": "west-1"},
		map[string]string{"west-1": "maxtime"},
		map[string]string{"maxtime": "maxtime"},
	)
	if err != nil {
		t.Fatalf("buildConfig returned error: %v", err)
	}
	if cfg.DefaultTimezone != "" {
		t.Fatalf("cfg.DefaultTimezone = %q, want empty", cfg.DefaultTimezone)
	}
	if cfg.NATSURL != "" {
		t.Fatalf("cfg.NATSURL = %q, want empty", cfg.NATSURL)
	}
}

func TestBuildConfigNilTypeMethods(t *testing.T) {
	cfg, err := buildConfig(
		map[string]string{"tok-a": "west-1"},
		map[string]string{"west-1": "maxtime"},
		nil,
	)
	if err != nil {
		t.Fatalf("buildConfig returned error: %v", err)
	}
	if len(cfg.TypeMethods) != 0 {
		t.Fatalf("len(cfg.TypeMethods) = %d, want 0", len(cfg.TypeMethods))
	}
}

func TestBuildConfigNoPollers(t *testing.T) {
	if _, err := buildConfig(nil, nil, nil); err != nil {
		t.Fatalf("buildConfig with no pollers returned error: %v", err)
	}
}

func TestBuildConfigUnboundInstanceErrors(t *testing.T) {
	const secret = "tok-very-secret"
	tokens := map[string]string{secret: "west-1", "tok-b": "east-2"}
	pollerMethods := map[string]string{"east-2": "maxtime"}

	_, err := buildConfig(tokens, pollerMethods, nil)
	if !errors.Is(err, coord.ErrNoMethod) {
		t.Fatalf("buildConfig error = %v, want coord.ErrNoMethod", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatal("buildConfig error contains a token")
	}
}

func TestBuildConfigMatchesCheckPollerMethods(t *testing.T) {
	tokens := map[string]string{"tok-a": "west-1"}
	pollerMethods := map[string]string{"east-2": "maxtime"}

	want := coord.CheckPollerMethods(tokens, pollerMethods)
	if want == nil {
		t.Fatal("coord.CheckPollerMethods returned nil for an unbound instance")
	}
	_, err := buildConfig(tokens, pollerMethods, nil)
	if err == nil {
		t.Fatal("buildConfig returned nil error for an unbound instance")
	}
	if err.Error() != want.Error() {
		t.Fatalf("buildConfig error = %q, want %q", err.Error(), want.Error())
	}
}
