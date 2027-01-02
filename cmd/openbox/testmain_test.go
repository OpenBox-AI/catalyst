package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// TestMain is the asserted-hermeticity control for the package that owns
// `init`, matching the one in internal/adapters/claude-code and
// internal/adapters/codex.
//   - It does NOT redirect the working directory.
//   - It pins the Go tool's caches to their real locations before moving HOME.
func TestMain(m *testing.M) {
	// Only the installed-model replay child needs the test ownership seam.
	// Its parent supplies a private managed root and a fresh hook environment.
	if root := os.Getenv(catalystJevTestRoot); filepath.IsAbs(root) && len(os.Args) == 5 && os.Args[1] == "hook" && os.Args[3] == managedHookArg {
		devconfig.SetManagedRootForTest(root)
		devconfig.SetAdminOwnerForTest(func(string) bool { return true })
		lms.JevScorerSHA256 = os.Getenv(catalystJevTestPin)
		approvalKeyStoreForTest = "file"
		main()
		return
	}
	scrubAmbientSessionEnv()
	sharedMacFn = func() bool { return false }
	relayVPNState = func() *bool { return new(false) }
	// The Windows scheduler belongs to the login account, independently of HOME.
	listUninstallTasks = nil
	listEarlierSetupTasks = nil

	if os.Getenv("GOCACHE") == "" {
		if dir, err := os.UserCacheDir(); err == nil && dir != "" {
			os.Setenv("GOCACHE", filepath.Join(dir, "go-build"))
		}
	}
	if os.Getenv("GOPATH") == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			os.Setenv("GOPATH", filepath.Join(home, "go"))
		}
	}

	sentinel, err := os.MkdirTemp("", "openbox-hermetic-home-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "hermeticity guard: cannot create sentinel dir: %v\n", err)
		os.Exit(1)
	}
	xdgConfig := filepath.Join(sentinel, "xdg-config")
	os.Setenv("HOME", sentinel)
	os.Setenv("XDG_CONFIG_HOME", xdgConfig)

	// Every test home stands for the account's own home, so unit labels are
	// the plain ones the suite asserts; the tests about a second home on the
	// same account set laneservice.IsAccountHome themselves.
	laneservice.IsAccountHome = func(string) bool { return true }
	// No test reads or writes /Library, /etc or Program Files, or asks for an
	// administrator: every administrator-owned location lives under the
	// sentinel, and the elevated step runs in-process, as the test user.
	systemRoot, err := os.MkdirTemp("", "openbox-managed-root-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "managed root: %v\n", err)
		os.Exit(1)
	}
	if resolved, err := filepath.EvalSymlinks(systemRoot); err == nil {
		systemRoot = resolved // the scanner refuses a path through a link (/var on macOS)
	}
	hookFixtureImage = filepath.Join(systemRoot, "hook-fixture.exe")
	managed := filepath.Join(systemRoot, "system")
	devconfig.SetManagedRootForTest(managed)
	// The Go linker accepts a quoted argument for paths containing spaces.
	// Set the existing test seam in the child image before package initialization.
	quote := "'"
	if strings.Contains(managed, quote) {
		quote = `"`
	}
	testBuildLdflags = "-ldflags=" + testBuildX + " -X " + quote + "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig.managedRoot=" + managed + quote
	testBuildLdflags += " -X github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow.ancestryRootForTest=" + strconv.Itoa(os.Getpid())
	elevateFn = elevateInProcessForTest
	standInEngine(filepath.Join(systemRoot, "bin", "openbox"))
	// No test may show the real Touch ID or password prompt: by default the
	// machine has none, and a test that needs one fakes the answer.
	confirmOutOfBand = func(io.Writer, string) error { return errNoOutOfBandConfirm }
	// Nor reach the real Windows approval service for its consent window: by
	// default the developer consents, as a Mac without the prompt lets the
	// command keep its own gate, and a test about the window answers it itself.
	serviceConsentFn = func(string) error { return nil }
	// Most of this package's tests are about an install with the relay; the
	// consent question itself is covered by relay_test.go.
	relayConsentedFn = func() bool { return true }
	refuseTheRealSupervisor()
	refuseTheRealMuse()
	// No test reads or writes the real Keychain or reaches a Windows
	// service: approvals are signed with the tests' key, and the install's
	// key store is in memory.
	restoreSigner := approvalsigtest.Use()
	keyStoreFn = func() secretStore { return testKeyStore }

	// Session scratch folders (storage cleanup) are made in a folder of the
	// run's own, never in the developer's temporary folder.
	scratchDir, err := os.MkdirTemp("", "openbox-test-scratch-")
	if err != nil {
		panic(err)
	}
	os.Setenv("OPENBOX_SCRATCH_DIR", scratchDir)
	code := m.Run()
	os.RemoveAll(scratchDir)
	restoreSigner()

	if leaks := filesUnder(sentinel, goConfigDirs(sentinel, xdgConfig)); len(leaks) > 0 {
		fmt.Fprintf(os.Stderr, "HERMETICITY VIOLATION: %d file(s) written under the sentinel HOME; "+
			"a test escaped isolateHome and would have written into the developer's real home:\n", len(leaks))
		for _, l := range leaks {
			fmt.Fprintf(os.Stderr, "  %s\n", l)
		}
		if code == 0 {
			code = 1
		}
	}
	os.RemoveAll(sentinel)
	os.RemoveAll(systemRoot)
	os.Exit(code)
}

// refuseTheRealSupervisor makes every seam that leaves this process fail loudly
// by default, so a test can only reach a supervisor by asking for a fake one.
//
// The hermeticity guard above cannot see this class of escape: `launchctl`
// writes nowhere under the sentinel at all, so a test that starts a unit
// leaves no file for the walk to find. What it leaves is a unit whose
// ProgramArguments name os.Executable() — the test binary — with KeepAlive and
// Restart=always, which the supervisor then restart-loops. portOccupied and
// waitForListener dial 127.0.0.1 for real, so they also answer from the
// developer's own lanes.
//
// It panics rather than returning an error on purpose: the lane install path
// swallows a failure into a warning, so an errored seam would leave a test green
// and this guard silent. newLaneHarness and stubSupervisor replace these per
// test; anything reaching them here has escaped both.
// realPortOccupied and realWaitForListener are the genuine probes, kept so a
// test that deliberately binds its own loopback listener can opt back in. That
// is what stubSupervisor does: proving the readiness gate works needs a real
// dial against a real socket.
var (
	realPortOccupied    func(string) (bool, string)
	realWaitForListener func(string, time.Duration) bool
	realWaitForPortFree func(string, time.Duration) bool
)

// withRealProbes opts one test back into the genuine loopback probes, for the
// tests that are ABOUT those probes and bind their own sockets to exercise
// them. Everything else keeps TestMain's refusal.
func withRealProbes(t *testing.T) {
	t.Helper()
	origProbe, origListen, origFree := portOccupied, waitForListenerFn, waitForPortFreeFn
	t.Cleanup(func() { portOccupied, waitForListenerFn, waitForPortFreeFn = origProbe, origListen, origFree })
	portOccupied, waitForListenerFn, waitForPortFreeFn = realPortOccupied, realWaitForListener, realWaitForPortFree
}

// refuseTheRealMuse makes every `muse` subprocess fail loudly by default. The
// install's version gate and doctor's probes all run through providers.MuseRunner,
// and a developer machine that has Muse installed would otherwise answer them
// from the real binary, starting a real (if model-free) session from a test.
func refuseTheRealMuse() {
	providers.MuseRunner = func(_ context.Context, _ string, args ...string) (providers.MuseRunResult, error) {
		panic("reached the real muse binary from a test: use withMuseRunner (ran muse " + strings.Join(args, " ") + ")")
	}
}

func refuseTheRealSupervisor() {
	const escaped = "reached the real supervisor from a test: use newLaneHarness or stubSupervisor"
	probeWindowsTelemetry = func(string) error { panic(escaped + " (real Windows telemetry listener)") }
	startLaneTask = func(laneIdentity) error { panic(escaped + " (start Windows task)") }
	stopLaneTask = func(laneIdentity) error { panic(escaped + " (stop Windows task)") }
	captureLaneTask = func(laneIdentity) error { panic(escaped + " (capture Windows task)") }
	inspectLaneTask = func(string, string) (laneservice.WindowsTaskState, error) { panic(escaped + " (inspect Windows task)") }
	laneStartupExit = func(laneIdentity, time.Time) error { panic(escaped + " (startup status)") }
	currentLanePID = func(laneservice.Spec, laneIdentity, string, string) int { return 0 }
	realPortOccupied, realWaitForListener, realWaitForPortFree = portOccupied, waitForListenerFn, waitForPortFreeFn
	run = func(name string, args ...string) error {
		panic(escaped + " (ran " + name + " " + strings.Join(args, " ") + ")")
	}
	readSupervisor = func(name string, args ...string) (string, error) {
		panic(escaped + " (read " + name + " " + strings.Join(args, " ") + ")")
	}
	currentUID = func() string { panic(escaped + " (currentUID)") }
	portOccupied = func(string) (bool, string) { panic(escaped + " (portOccupied dials a real port)") }
	waitForListenerFn = func(string, time.Duration) bool { panic(escaped + " (waitForListener dials a real port)") }
	waitForPortFreeFn = func(string, time.Duration) bool { panic(escaped + " (waitForPortFree dials a real port)") }
	installLaneUnitFn = func(laneservice.Spec, string, string, string) error { panic(escaped + " (installLaneUnit)") }
	uninstallLaneUnitFn = func(laneservice.Spec, string, string) error { panic(escaped + " (uninstallLaneUnit)") }
	installUnitFn = func(string, string, string, string, string, bool) error { panic(escaped + " (installUnit)") }
	uninstallUnitFn = func(string, string) error { panic(escaped + " (uninstallUnit)") }
	waitForScannerFn = func(laneIdentity, string, time.Duration) error {
		panic(escaped + " (waitForScanner dials a real socket)")
	}
	waitForResourcesFn = func(laneIdentity, string, time.Duration) error {
		panic(escaped + " (waitForResources dials a real socket)")
	}
	// The system PAC step shells to sudo, networksetup and security; refused by
	// default for the same reason as everything above. fakeSupervisor and
	// newLaneHarness are the only fixtures that opt back in (with a no-op, not
	// a real Runner), and a dedicated systempac_test.go test restores the real
	// activation functions and drives systemPACRunner with its own fake.
	activateSystemPACFn = func(context.Context, activation.Runner, activation.Plan) (activation.Outcome, error) {
		panic(escaped + " (activateSystemPAC)")
	}
	deactivateSystemPACFn = func(context.Context, activation.Runner, activation.SystemEntry) (activation.Report, error) {
		panic(escaped + " (deactivateSystemPAC)")
	}
	liveSystemPACFn = func(context.Context, activation.Runner) ([]activation.ScopeState, error) {
		panic(escaped + " (liveSystemPAC)")
	}
	systemPACRunner = func(context.Context, string, ...string) ([]byte, error) {
		panic(escaped + " (systemPACRunner)")
	}
}

func filesUnder(root string, skipDirs []string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			out = append(out, fmt.Sprintf("(walk error at %s: %v)", path, err))
			return nil
		}
		if !d.IsDir() {
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				rel = path
			}
			for _, prefix := range skipDirs {
				if strings.HasPrefix(rel, prefix) {
					return nil
				}
			}
			out = append(out, rel)
		}
		return nil
	})
	return out
}

// goConfigDirs returns the sentinel-relative directories where the Go
// toolchain keeps its own bookkeeping. Skipping only a `go/` directory cannot
// mask us: our own writes land under `openbox/`.
func goConfigDirs(sentinel, xdgConfig string) []string {
	sep := string(filepath.Separator)
	dirs := []string{
		filepath.Join("Library", "Application Support", "go") + sep, // macOS
		filepath.Join(".config", "go") + sep,                        // a child that clears XDG_CONFIG_HOME
	}
	if rel, err := filepath.Rel(sentinel, xdgConfig); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		dirs = append(dirs, filepath.Join(rel, "go")+sep)
	}
	return dirs
}
