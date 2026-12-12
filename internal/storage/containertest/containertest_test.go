package containertest

// ASSUMPTIONS:
// - Start(t, e) checks podman with exec.LookPath and TSIGMA_SKIP_CONTAINERS == "1" and calls t.Skipf when skipping.
// - Start does not require Main (mainActive) to have run before it attempts start(e).
// - The recording TB also intercepts Fatal, FailNow, Skip and SkipNow so any terminating call ends only its goroutine.
// - runCmd receives name "podman", so a podman run call has "run" as its first argument.

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// containertestStartWait bounds how long a test waits for one Start goroutine.
const containertestStartWait = 5 * time.Second

// containertestRecordingTB records Fatalf/Skipf messages and ends the
// calling goroutine with runtime.Goexit, like the real testing.TB does.
type containertestRecordingTB struct {
	testing.TB
	fatals []string
	skips  []string
}

func (r *containertestRecordingTB) Helper() {}

func (r *containertestRecordingTB) Fatalf(format string, args ...any) {
	r.fatals = append(r.fatals, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

func (r *containertestRecordingTB) Fatal(args ...any) {
	r.fatals = append(r.fatals, fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *containertestRecordingTB) FailNow() {
	r.fatals = append(r.fatals, "FailNow")
	runtime.Goexit()
}

func (r *containertestRecordingTB) Skipf(format string, args ...any) {
	r.skips = append(r.skips, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

func (r *containertestRecordingTB) Skip(args ...any) {
	r.skips = append(r.skips, fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *containertestRecordingTB) SkipNow() {
	r.skips = append(r.skips, "SkipNow")
	runtime.Goexit()
}

// containertestStartInGoroutine calls Start for e with a recording TB in its
// own goroutine and waits for it to return or Goexit.
func containertestStartInGoroutine(t *testing.T, e storage.Engine) *containertestRecordingTB {
	t.Helper()
	rec := &containertestRecordingTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Start(rec, e)
	}()
	select {
	case <-done:
	case <-time.After(containertestStartWait):
		t.Fatalf("containertest.Start(%s) did not return within %v", e, containertestStartWait)
	}
	return rec
}

func TestRunArgsSetsMaxLifetimeTimeout(t *testing.T) {
	s, err := specFor(storage.Oracle)
	if err != nil {
		t.Fatalf("containertest.specFor: %v", err)
	}
	args := runArgs(s, "n", 1234, "pw")
	if len(args) == 0 {
		t.Fatalf("runArgs returned no arguments")
	}

	timeoutIdx := -1
	for i, a := range args {
		if a == "--timeout" {
			timeoutIdx = i
			break
		}
	}
	if timeoutIdx < 0 {
		t.Fatalf("runArgs %q has no --timeout", args)
	}
	if timeoutIdx+1 >= len(args) || args[timeoutIdx+1] != "1800" {
		t.Errorf("runArgs %q: --timeout not immediately followed by \"1800\"", args)
	}

	hasRm := false
	for _, a := range args {
		if a == "--rm" {
			hasRm = true
			break
		}
	}
	if !hasRm {
		t.Errorf("runArgs %q has no --rm", args)
	}

	if last := args[len(args)-1]; last != s.image {
		t.Errorf("runArgs last element = %q, want image %q", last, s.image)
	}
}

func TestStartRemembersFailedStart(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skipf("podman not on PATH: %v", err)
	}
	t.Setenv("TSIGMA_SKIP_CONTAINERS", "")

	origRunCmd := runCmd
	runCalls := 0
	runCmd = func(name string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "run" {
			runCalls++
			return "boom", errors.New("exit status 125")
		}
		return "", nil
	}
	t.Cleanup(func() {
		runCmd = origRunCmd
		mu.Lock()
		defer mu.Unlock()
		delete(failed, storage.MySQL)
		delete(running, storage.MySQL)
	})

	first := containertestStartInGoroutine(t, storage.MySQL)
	second := containertestStartInGoroutine(t, storage.MySQL)

	if len(first.skips) != 0 || len(second.skips) != 0 {
		t.Fatalf("Start skipped unexpectedly: first %q, second %q", first.skips, second.skips)
	}
	if runCalls != 1 {
		t.Errorf("podman run calls = %d, want 1", runCalls)
	}
	if len(first.fatals) != 1 {
		t.Errorf("first Start Fatalf calls = %q, want exactly one", first.fatals)
	}
	if len(second.fatals) != 1 {
		t.Fatalf("second Start Fatalf calls = %q, want exactly one", second.fatals)
	}
	if !strings.Contains(second.fatals[0], "failed earlier in this test binary") {
		t.Errorf("second Start message = %q, want it to contain %q", second.fatals[0], "failed earlier in this test binary")
	}
}
