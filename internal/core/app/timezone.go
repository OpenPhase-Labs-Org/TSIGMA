package app

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// ErrNoSystemTimezone is returned when no IANA zone name can be found for
// the host system.
var ErrNoSystemTimezone = errors.New("app: no system timezone")

const (
	localtimePath = "/etc/localtime"
	timezonePath  = "/etc/timezone"
	zoneinfoDir   = "zoneinfo/"
)

// tzSources holds the places systemTimezone reads the host zone from, as
// func fields so tests can replace them.
type tzSources struct {
	GOOS        string
	Getenv      func(key string) string
	Readlink    func(name string) (string, error)
	ReadFile    func(name string) ([]byte, error)
	WindowsZone func() (string, error)
}

// SystemTimezone returns the host system's zone by IANA name, found best
// effort from TZ, /etc/localtime, /etc/timezone or (on Windows) tzutil. It
// returns an error wrapping ErrNoSystemTimezone when no source yields a name.
func SystemTimezone() (string, error) {
	return systemTimezone(tzSources{
		GOOS:        runtime.GOOS,
		Getenv:      os.Getenv,
		Readlink:    os.Readlink,
		ReadFile:    os.ReadFile,
		WindowsZone: tzutilZone,
	})
}

// tzutilZone returns the Windows zone name printed by `tzutil /g`.
func tzutilZone() (string, error) {
	out, err := exec.Command("tzutil", "/g").Output()
	if err != nil {
		return "", fmt.Errorf("app: tzutil /g: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// systemTimezone finds the host zone name from src. Sources are tried in
// order and the first one that yields a valid IANA name wins; a source that
// is absent, unreadable, unknown or invalid is skipped.
func systemTimezone(src tzSources) (string, error) {
	if name := strings.TrimPrefix(src.Getenv("TZ"), ":"); validZoneName(name) {
		return name, nil
	}
	if src.GOOS == "windows" {
		if name, err := src.WindowsZone(); err == nil {
			if iana := windowsZones[name]; validZoneName(iana) {
				return iana, nil
			}
		}
		return "", fmt.Errorf("app: tried TZ and tzutil: %w", ErrNoSystemTimezone)
	}
	if target, err := src.Readlink(localtimePath); err == nil {
		if i := strings.LastIndex(target, zoneinfoDir); i >= 0 {
			if name := target[i+len(zoneinfoDir):]; validZoneName(name) {
				return name, nil
			}
		}
	}
	if body, err := src.ReadFile(timezonePath); err == nil {
		if name := firstNonEmptyLine(string(body)); validZoneName(name) {
			return name, nil
		}
	}
	return "", fmt.Errorf("app: tried TZ, %s and %s: %w", localtimePath, timezonePath, ErrNoSystemTimezone)
}

// firstNonEmptyLine returns the first line of s that is not blank, trimmed.
func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// validZoneName accepts IANA names only; the empty name and "Local" are
// host-dependent and rejected. It mirrors validTimezone in
// internal/core/signals.
func validZoneName(name string) bool {
	if name == "" || name == "Local" {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}
