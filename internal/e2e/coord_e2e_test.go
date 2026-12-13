package e2e

// ASSUMPTIONS:
// - The go toolchain is on PATH when the tests run, and the test cwd is internal/e2e.
// - A poller with an unknown token is refused by the core and so never receives an assignment;
//   one second of real time is enough to observe that no collect happens.

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/core/signals"
)

const (
	e2eModule      = "github.com/OpenPhase-Labs-Org/tsigma"
	e2eToken       = "e2e-token-1"
	e2ePollerID    = "poller-1"
	e2eRepoRootRel = "../.."
)

func e2eTokens() map[string]string {
	return map[string]string{e2eToken: e2ePollerID}
}

func TestE2ESignalBeforePoller(t *testing.T) {
	core := startCore(t, e2eTokens())
	upsertSignal(t, core, pollableSignal("sig-before"))

	stub := newStubCollector(0)
	startPoller(t, core.Addr, e2eToken, stub)

	waitFor(t, "stub collects sig-before", func() bool { return stub.Calls("sig-before") >= 1 })
	mark := waitForStoredMark(t, core, "sig-before")
	if !strings.HasPrefix(mark.LastFilename, "sig-before-") {
		t.Fatalf("stored LastFilename = %q, want one the stub reported for sig-before", mark.LastFilename)
	}
	if mark.LastEventTimestamp == nil {
		t.Fatalf("stored mark has no LastEventTimestamp")
	}
	if mark.LastSuccessfulPoll == nil {
		t.Fatalf("stored mark has no LastSuccessfulPoll")
	}
}

func TestE2ESignalAfterPoller(t *testing.T) {
	core := startCore(t, e2eTokens())
	stub := newStubCollector(0)
	startPoller(t, core.Addr, e2eToken, stub)

	// Let the poller connect and get its (empty) full assignment first.
	time.Sleep(200 * time.Millisecond)
	upsertSignal(t, core, pollableSignal("sig-after"))

	waitFor(t, "stub collects sig-after", func() bool { return stub.Calls("sig-after") >= 1 })
	mark := waitForStoredMark(t, core, "sig-after")
	if !strings.HasPrefix(mark.LastFilename, "sig-after-") {
		t.Fatalf("stored LastFilename = %q, want one the stub reported for sig-after", mark.LastFilename)
	}
}

func TestE2EUnpollable(t *testing.T) {
	core := startCore(t, e2eTokens())
	unpollable := pollableSignal("sig-nocollect")
	unpollable.Metadata = map[string]any{}
	upsertSignal(t, core, unpollable)
	upsertSignal(t, core, pollableSignal("sig-ok"))

	stub := newStubCollector(0)
	startPoller(t, core.Addr, e2eToken, stub)

	waitForStoredMark(t, core, "sig-ok")
	if n := stub.Calls("sig-nocollect"); n != 0 {
		t.Fatalf("unpollable signal collected %d times, want 0", n)
	}
	if _, ok := core.App.Store().Checkpoints().Get("sig-nocollect", signals.MethodHTTPPull); ok {
		t.Fatalf("unpollable signal has a stored mark")
	}
}

func TestE2EUnknownToken(t *testing.T) {
	core := startCore(t, e2eTokens())
	upsertSignal(t, core, pollableSignal("sig-guarded"))

	stub := newStubCollector(0)
	startPoller(t, core.Addr, "not-a-known-token", stub)

	time.Sleep(time.Second)
	if n := stub.Total(); n != 0 {
		t.Fatalf("poller with unknown token collected %d times, want 0", n)
	}
	if _, ok := core.App.Store().Checkpoints().Get("sig-guarded", signals.MethodHTTPPull); ok {
		t.Fatalf("mark stored for a poller with an unknown token")
	}
}

func TestE2EBinariesBuild(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "-C", e2eRepoRootRel,
		"build", "-o", t.TempDir(), "./cmd/tsigma", "./cmd/poller-maxtime").CombinedOutput()
	if err != nil {
		t.Fatalf("go build cmd/tsigma cmd/poller-maxtime: %v\n%s", err, out)
	}
}

func TestE2EPollerImportsNoCore(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "-C", e2eRepoRootRel,
		"list", "-deps", "./cmd/poller-maxtime").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/poller-maxtime: %v\n%s", err, out)
	}
	deps := strings.Split(strings.TrimSpace(string(out)), "\n")

	wantGen := "github.com/OpenPhase-Labs-Org/tsigma-contract/gen/go/tsigma/method/v1"
	found := false
	for _, d := range deps {
		d = strings.TrimSpace(d)
		if d == wantGen {
			found = true
		}
		if strings.HasPrefix(d, e2eModule+"/internal/core") {
			t.Errorf("cmd/poller-maxtime depends on core package %s", d)
		}
	}
	if !found {
		t.Fatalf("cmd/poller-maxtime deps do not include %s; got:\n%s", wantGen, out)
	}
}
