package app

// ASSUMPTIONS:
// - A tzSources func field left nil is never called for a GOOS that does not use it; every test
//   still sets all four fields so a wrong-OS call is detected rather than a nil-func panic.
// - A Readlink or ReadFile double that returns an error models an absent or unreadable source.
// - TZ (source 1) applies on every GOOS, including windows, since the brief does not restrict it.
// - SystemTimezone reads TZ through os.Getenv, so t.Setenv("TZ", ...) controls its first source.

import (
	"errors"
	"io/fs"
	"testing"
)

const (
	tzTestLocaltimePath = "/etc/localtime"
	tzTestTimezonePath  = "/etc/timezone"
)

// tzTestDoubles builds a tzSources from plain data. An empty TZ means unset, a missing link or
// file means absent, and a windowsErr makes WindowsZone fail.
type tzTestDoubles struct {
	goos        string
	env         map[string]string
	links       map[string]string
	files       map[string]string
	windowsName string
	windowsErr  error

	readlinkCalls int
	readFileCalls int
	windowsCalls  int
}

func (d *tzTestDoubles) sources() tzSources {
	return tzSources{
		GOOS: d.goos,
		Getenv: func(key string) string {
			return d.env[key]
		},
		Readlink: func(name string) (string, error) {
			d.readlinkCalls++
			target, ok := d.links[name]
			if !ok {
				return "", &fs.PathError{Op: "readlink", Path: name, Err: fs.ErrNotExist}
			}
			return target, nil
		},
		ReadFile: func(name string) ([]byte, error) {
			d.readFileCalls++
			body, ok := d.files[name]
			if !ok {
				return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
			}
			return []byte(body), nil
		},
		WindowsZone: func() (string, error) {
			d.windowsCalls++
			if d.windowsErr != nil {
				return "", d.windowsErr
			}
			return d.windowsName, nil
		},
	}
}

func tzTestWant(t *testing.T, d *tzTestDoubles, want string) {
	t.Helper()
	got, err := systemTimezone(d.sources())
	if err != nil {
		t.Fatalf("systemTimezone() error = %v, want %q", err, want)
	}
	if got != want {
		t.Fatalf("systemTimezone() = %q, want %q", got, want)
	}
}

func tzTestWantNone(t *testing.T, d *tzTestDoubles) {
	t.Helper()
	got, err := systemTimezone(d.sources())
	if err == nil {
		t.Fatalf("systemTimezone() = %q, nil; want error wrapping ErrNoSystemTimezone", got)
	}
	if !errors.Is(err, ErrNoSystemTimezone) {
		t.Fatalf("systemTimezone() error = %v, want it to wrap ErrNoSystemTimezone", err)
	}
	if got != "" {
		t.Fatalf("systemTimezone() name = %q on error, want empty", got)
	}
}

func TestSystemTimezoneTZWins(t *testing.T) {
	d := &tzTestDoubles{
		goos:  "linux",
		env:   map[string]string{"TZ": "America/Chicago"},
		links: map[string]string{tzTestLocaltimePath: "/usr/share/zoneinfo/America/New_York"},
		files: map[string]string{tzTestTimezonePath: "Europe/Berlin\n"},
	}
	tzTestWant(t, d, "America/Chicago")
}

func TestSystemTimezoneTZColon(t *testing.T) {
	d := &tzTestDoubles{
		goos: "linux",
		env:  map[string]string{"TZ": ":America/Denver"},
	}
	tzTestWant(t, d, "America/Denver")
}

func TestSystemTimezoneTZOnWindows(t *testing.T) {
	d := &tzTestDoubles{
		goos:        "windows",
		env:         map[string]string{"TZ": "America/Chicago"},
		windowsName: "Eastern Standard Time",
	}
	tzTestWant(t, d, "America/Chicago")
}

func TestSystemTimezoneBadTZ(t *testing.T) {
	for _, tz := range []string{"Not/AZone", "Local", ":", ":Local"} {
		t.Run(tz, func(t *testing.T) {
			d := &tzTestDoubles{
				goos:  "linux",
				env:   map[string]string{"TZ": tz},
				links: map[string]string{tzTestLocaltimePath: "/usr/share/zoneinfo/America/New_York"},
			}
			tzTestWant(t, d, "America/New_York")
		})
	}
}

func TestSystemTimezoneSymlinkForms(t *testing.T) {
	cases := []struct {
		name   string
		goos   string
		target string
	}{
		{"absolute", "linux", "/usr/share/zoneinfo/America/New_York"},
		{"relative RHEL 9", "linux", "../usr/share/zoneinfo/America/New_York"},
		{"macOS", "darwin", "/var/db/timezone/zoneinfo/America/New_York"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &tzTestDoubles{
				goos:  tc.goos,
				links: map[string]string{tzTestLocaltimePath: tc.target},
			}
			tzTestWant(t, d, "America/New_York")
		})
	}
}

func TestSystemTimezoneLocaltimeFirst(t *testing.T) {
	d := &tzTestDoubles{
		goos:  "linux",
		links: map[string]string{tzTestLocaltimePath: "/usr/share/zoneinfo/America/New_York"},
		files: map[string]string{tzTestTimezonePath: "Europe/Berlin\n"},
	}
	tzTestWant(t, d, "America/New_York")
}

func TestSystemTimezoneNoZoneinfo(t *testing.T) {
	d := &tzTestDoubles{
		goos:  "linux",
		links: map[string]string{tzTestLocaltimePath: "/some/other/place"},
		files: map[string]string{tzTestTimezonePath: "Europe/Berlin\n"},
	}
	tzTestWant(t, d, "Europe/Berlin")
}

func TestSystemTimezoneUnknownZone(t *testing.T) {
	d := &tzTestDoubles{
		goos:  "linux",
		links: map[string]string{tzTestLocaltimePath: "/usr/share/zoneinfo/Not/AZone"},
		files: map[string]string{tzTestTimezonePath: "Europe/Berlin\n"},
	}
	tzTestWant(t, d, "Europe/Berlin")
}

func TestSystemTimezoneEtcNoSymlink(t *testing.T) {
	d := &tzTestDoubles{
		goos:  "linux",
		files: map[string]string{tzTestTimezonePath: "Europe/Berlin\n"},
	}
	tzTestWant(t, d, "Europe/Berlin")
}

func TestSystemTimezoneEtcFirstLine(t *testing.T) {
	d := &tzTestDoubles{
		goos:  "linux",
		files: map[string]string{tzTestTimezonePath: "\n   \n  Europe/Berlin  \nAmerica/Chicago\n"},
	}
	tzTestWant(t, d, "Europe/Berlin")
}

func TestSystemTimezoneUnixSkipsWindows(t *testing.T) {
	d := &tzTestDoubles{
		goos:        "linux",
		windowsName: "Eastern Standard Time",
	}
	tzTestWantNone(t, d)
	if d.windowsCalls != 0 {
		t.Fatalf("WindowsZone called %d times on linux, want 0", d.windowsCalls)
	}
}

func TestSystemTimezoneWindowsMaps(t *testing.T) {
	cases := map[string]string{
		"Eastern Standard Time": "America/New_York",
		"Central Standard Time": "America/Chicago",
	}
	for windowsName, want := range cases {
		t.Run(windowsName, func(t *testing.T) {
			d := &tzTestDoubles{
				goos:        "windows",
				windowsName: windowsName,
			}
			tzTestWant(t, d, want)
		})
	}
}

func TestSystemTimezoneWindowsSkipsUnix(t *testing.T) {
	d := &tzTestDoubles{
		goos:        "windows",
		links:       map[string]string{tzTestLocaltimePath: "/usr/share/zoneinfo/Europe/Berlin"},
		files:       map[string]string{tzTestTimezonePath: "Europe/Berlin\n"},
		windowsName: "Eastern Standard Time",
	}
	tzTestWant(t, d, "America/New_York")
	if d.readlinkCalls != 0 || d.readFileCalls != 0 {
		t.Fatalf("on windows Readlink called %d, ReadFile called %d times; want 0 and 0",
			d.readlinkCalls, d.readFileCalls)
	}
}

func TestSystemTimezoneWindowsUnknown(t *testing.T) {
	d := &tzTestDoubles{
		goos:        "windows",
		windowsName: "No Such Standard Time",
	}
	tzTestWantNone(t, d)
}

func TestSystemTimezoneWindowsError(t *testing.T) {
	d := &tzTestDoubles{
		goos:       "windows",
		windowsErr: errors.New("tzutil: not found"),
	}
	tzTestWantNone(t, d)
}

func TestSystemTimezoneNoSourceFails(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			tzTestWantNone(t, &tzTestDoubles{goos: goos})
		})
	}
}

func TestSystemTimezoneAllRejected(t *testing.T) {
	d := &tzTestDoubles{
		goos:  "linux",
		env:   map[string]string{"TZ": "Local"},
		links: map[string]string{tzTestLocaltimePath: "/usr/share/zoneinfo/Not/AZone"},
		files: map[string]string{tzTestTimezonePath: "\n  \nAlso/NotAZone\n"},
	}
	tzTestWantNone(t, d)
}

func TestSystemTimezoneEtcEmpty(t *testing.T) {
	d := &tzTestDoubles{
		goos:  "linux",
		files: map[string]string{tzTestTimezonePath: "\n \n"},
	}
	tzTestWantNone(t, d)
}

func TestSystemTimezoneReadsTZ(t *testing.T) {
	t.Setenv("TZ", ":America/Chicago")
	got, err := SystemTimezone()
	if err != nil {
		t.Fatalf("SystemTimezone() error = %v, want America/Chicago", err)
	}
	if got != "America/Chicago" {
		t.Fatalf("SystemTimezone() = %q, want %q", got, "America/Chicago")
	}
}
