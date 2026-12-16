package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devinit"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// testSpoolDeliver adapts a gatewayemit.Emitter's Deliver seam onto a plain
// on-disk spool for the transport tests that pre-date the daemon's in-process
// sender: they assert on what a real spool file holds (SessionPath, file
// locking, rotation), which hookflow.Spool.Append still does exactly as
// before. The daemon itself no longer spools its own lane records; this is a
// test double standing in for its (now in-process) bounded pool.
func testSpoolDeliver(dir string) func(context.Context, client.DevEvent) bool {
	spool := hookflow.Spool{Dir: dir}
	return func(_ context.Context, ev client.DevEvent) bool {
		return spool.Append(ev) == nil
	}
}

type fakeReg struct {
	reg    *backend.Registration
	create int
}

func (f *fakeReg) Create(_ context.Context, req backend.CreateAgentRequest) (*backend.Registration, error) {
	f.create++
	reg := *f.reg
	// A real backend persists exactly the kid this machine submitted; echoing
	// it here means a fixture's own Identity.Kid literal never has to match
	// what workloadauth.PublicJWK derives from whichever key the case used.
	if req.IdentityVerification != nil {
		reg.Identity.Kid = req.IdentityVerification.PublicJWK["kid"]
	}
	return &reg, nil
}
func (f *fakeReg) FindByName(context.Context, string) (*backend.AgentSummary, error) {
	return nil, nil
}

func testApp(env map[string]string) (*app, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	a := &app{
		stdout: &out,
		stderr: &errb,
		getenv: func(k string) string { return env[k] },
		newRegistrar: func(_, _, _ string) devinit.Registrar {
			panic("newRegistrar should not be called in this path")
		},
		// Non-interactive by default. A test that did not script answers is a
		// test about something other than prompting, and this is the shape those
		// runs take in production -- a CI machine with no terminal.
		newPrompt: func() (prompt.Prompter, error) { return nil, prompt.ErrNotATerminal }}
	installLoginFakes(a)
	return a, &out, &errb
}

// The values the fake identity provider hands out. Plain words, not
// token-shaped, so nothing in the source looks like a credential; and built
// per process, so no compiled literal can match a file search. `init` copies
// the running executable (here, the test binary) into the plugin bundle, and
// a constant would be found there in its string table.
var (
	testTokenSuffix = strconv.FormatUint(rand.Uint64(), 36)
	testBearer      = "test-bearer-" + testTokenSuffix
	testRefresh1    = "test-refresh-1-" + testTokenSuffix
	testRefresh2    = "test-refresh-2-" + testTokenSuffix
)

const (
	testLoginEmail = "dev@example.test"
	// testLoginSubject is the account the stored login belongs to.
	testLoginSubject = "dev-subject-1"
	testOrgAlias     = "acme"
)

// loginFakes stands in for the identity provider: `auth`'s device login,
// `init`'s refresh of the stored login, and revocation all run against it, and
// each call is recorded. A test that asserts on the calls installs its own
// with installLoginFakes; testApp installs one by default, so no case reaches
// a real identity provider.
type loginFakes struct {
	logins    [][2]string // backend URL, organization
	stepUps   []devicelogin.StepUp
	refreshes [][3]string // backend URL, organization, refresh token
	revokes   []string    // refresh token
	revokedAt []string    // backend URL each revoke was sent to
	login     func() (*devicelogin.Result, error)
	stepUp    func() (*devicelogin.Result, error)
	refresh   func(refreshToken string) (*devicelogin.Result, error)
	revokeErr error
}

func installLoginFakes(a *app) *loginFakes {
	f := &loginFakes{
		login: func() (*devicelogin.Result, error) {
			return &devicelogin.Result{AccessToken: testBearer, RefreshToken: testRefresh1, Email: testLoginEmail, Subject: testLoginSubject}, nil
		},
		refresh: func(string) (*devicelogin.Result, error) {
			return &devicelogin.Result{AccessToken: testBearer, RefreshToken: testRefresh2, Email: testLoginEmail, Subject: testLoginSubject}, nil
		},
	}
	a.newLogin = func(_ context.Context, backendURL, org string) (*devicelogin.Result, error) {
		f.logins = append(f.logins, [2]string{backendURL, org})
		return f.login()
	}
	f.stepUp = f.login
	a.newStepUpLogin = func(_ context.Context, _, _ string, s devicelogin.StepUp) (*devicelogin.Result, error) {
		f.stepUps = append(f.stepUps, s)
		return f.stepUp()
	}
	a.newRefresh = func(_ context.Context, backendURL, org, refreshToken string) (*devicelogin.Result, error) {
		f.refreshes = append(f.refreshes, [3]string{backendURL, org, refreshToken})
		return f.refresh(refreshToken)
	}
	a.newRevoke = func(_ context.Context, backendURL string, refreshToken string) error {
		f.revokes = append(f.revokes, refreshToken)
		f.revokedAt = append(f.revokedAt, backendURL)
		return f.revokeErr
	}
	return f
}

// fakeRefreshToken is a refresh token shaped like the identity provider's: a
// JWT carrying the session it belongs to. Built in code, never a literal.
func fakeRefreshToken(t *testing.T, sid string) string {
	t.Helper()
	enc := base64.RawURLEncoding
	claims := map[string]any{"typ": "Offline", "nonce": strconv.FormatUint(rand.Uint64(), 36)}
	if sid != "" {
		claims["sid"] = sid
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return enc.EncodeToString([]byte(`{"alg":"HS512","typ":"JWT"}`)) + "." + enc.EncodeToString(payload) + "." + enc.EncodeToString([]byte("filler"))
}

// seedStoredLogin is what a completed `openbox auth` leaves behind: the login
// in the org-level secrets file and the organization alias in the org-level
// dev.json, where `init` reads both.
func seedStoredLogin(t *testing.T) {
	t.Helper()
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(orgEnv, map[string]string{devconfig.EnvLoginRefreshToken: testRefresh1}); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteConfig(orgConfigPathForTest(t), devconfig.Update{Organization: testOrgAlias}); err != nil {
		t.Fatal(err)
	}
}

// clearStoredLogin removes the stored login, leaving the rest of the org file.
func clearStoredLogin(t *testing.T) {
	t.Helper()
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(orgEnv, nil, devconfig.EnvLoginRefreshToken); err != nil {
		t.Fatal(err)
	}
}

// orgConfigPathForTest is the org-level dev.json as `auth` writes it: the
// OPENBOX_CONFIG pin when a fixture set one, else ~/.openbox/dev.json.
func orgConfigPathForTest(t *testing.T) string {
	t.Helper()
	if p := os.Getenv(devconfig.EnvConfigPath); p != "" {
		return p
	}
	p, err := devconfig.DevConfigWritePathFor("")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// isolateHome redirects everything `init` writes to outside its own arguments,
// so a command under test cannot reach the developer's real machine: The cwd
// and HOME dirs are deliberately separate temp dirs, so a caller asserting on
// the contents of the returned directory does not also see a plugin bundle or
// a .claude project tree.
//   - OPENBOX_HOME / OPENBOX_CONFIG; the credential file and dev.json;
//   - HOME; the Claude Code plugin bundle.
//   - The working directory.
func isolateHome(t *testing.T) string {
	t.Helper()
	dir := isolateHomeOnly(t)
	t.Setenv(devconfig.EnvConfigPath, filepath.Join(dir, "dev.json"))
	return dir
}

// isolateHomeOnly is isolateHome without the OPENBOX_CONFIG pin, for a test
// that needs each tool's dev.json to land in that tool's own directory. With
// the pin set, two tools share one dev.json and a per-tool test passes
// vacuously against the override -- which is the whole failure it exists to
// catch, so the pin is cleared rather than merely left alone.
//
// It binds claude-code, because that is what the command under test will bind
// and a fixture that seeds a different store than the command reads proves
// nothing. A test that wants another tool rebinds over this one.
func isolateHomeOnly(t *testing.T) string {
	t.Helper()
	dir := isolateHomeUnbound(t)
	bindProviderForTest(t, defaultTestProvider)
	return dir
}

// isolateHomeUnbound is isolateHomeOnly with nothing bound, for the one case
// that has to look like a real process before it learns which tool it is
// acting for: a git hook with no tool marker in its environment.
func isolateHomeUnbound(t *testing.T) string {
	t.Helper()
	// Each test's administrator-owned hook files are its own: one test's
	// install must not make the next test's user-level hooks stand down.
	isolateManaged(t)
	providerFixture(t, modelState(lms.Claude, lms.CodeModelNotReady, "run claude auth login"), modelState(lms.Codex, lms.CodeModelNotReady, "run codex login"))
	prevCatalog := inferenceCatalog
	t.Cleanup(func() { inferenceCatalog = prevCatalog })
	inferenceCatalog = func(_ context.Context, p string, cfg lms.InferenceConfig) []lms.ModelOption {
		pair := cfg.ProviderPair(p)
		return []lms.ModelOption{{Model: pair.Model, Efforts: []string{lms.ModelDefault, pair.Effort}}}
	}
	t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "absent"))

	dir := t.TempDir()
	t.Setenv(devconfig.EnvHome, dir)
	t.Setenv(devconfig.EnvConfigPath, "")
	t.Setenv("HOME", t.TempDir())
	// os.UserConfigDir reads XDG_CONFIG_HOME on Linux, not HOME, so without
	// this every test there shares TestMain's sentinel config dir.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	sinks := t.TempDir()
	for env, path := range map[string]string{
		devconfig.EnvEnforcementFile:    filepath.Join(sinks, "enforcements.jsonl"),
		devconfig.EnvPendingApprovalDir: filepath.Join(sinks, "pending-approvals"),
		"OPENBOX_ADVISORY_FILE":         filepath.Join(sinks, "advisories.jsonl")} {
		if os.Getenv(env) == "" {
			t.Setenv(env, path)
		}
	}

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("resolve working directory: %v", err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatalf("isolate working directory: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	fakeSupervisor(t, dir)
	return dir
}

// defaultTestProvider is the tool a fixture binds and seeds when a test does
// not say otherwise.
const defaultTestProvider = "claude-code"

// bindProviderForTest binds for the length of one test. A test binary
// dispatches many commands in one process, so the release is mandatory:
// without it the first bind would decide every later case's identity. Nothing
// that binds may call t.Parallel().
func bindProviderForTest(t *testing.T, tool string) {
	t.Helper()
	release, err := devconfig.BindProvider(tool)
	if err != nil {
		t.Fatalf("bind %s: %v", tool, err)
	}
	t.Cleanup(release)
}

// fakeSupervisor replaces every seam that leaves this process, and seeds the
// transport CA so a default install completes.
//
// It belongs here rather than in the tests that ask for it, because `init` now
// installs the lanes unconditionally: every one of the ~30 init invocations in
// this package would otherwise hand a unit naming the TEST BINARY to the real
// launchd, with KeepAlive and Restart=always, and dial the developer's own
// lanes to decide whether a port was free. TestMain refuses those seams by
// default so the omission cannot be silent; this is what makes the default
// path work.
func fakeSupervisor(t *testing.T, openboxHome string) {
	t.Helper()
	fakeWindowsSupervisor(t)
	origRun, origUID := run, currentUID
	origProbe, origListen, origFree := portOccupied, waitForListenerFn, waitForPortFreeFn
	origInstall, origUninstall := installLaneUnitFn, uninstallLaneUnitFn
	origGwInstall, origGwUninstall := installUnitFn, uninstallUnitFn
	origScanner, origResources := waitForScannerFn, waitForResourcesFn
	origActivatePAC, origDeactivatePAC, origLivePAC, origPACRunner :=
		activateSystemPACFn, deactivateSystemPACFn, liveSystemPACFn, systemPACRunner
	t.Cleanup(func() {
		run, currentUID = origRun, origUID
		waitForScannerFn, waitForResourcesFn = origScanner, origResources
		portOccupied, waitForListenerFn, waitForPortFreeFn = origProbe, origListen, origFree
		installLaneUnitFn, uninstallLaneUnitFn = origInstall, origUninstall
		installUnitFn, uninstallUnitFn = origGwInstall, origGwUninstall
		activateSystemPACFn, deactivateSystemPACFn, liveSystemPACFn, systemPACRunner =
			origActivatePAC, origDeactivatePAC, origLivePAC, origPACRunner
	})

	// The system PAC step is a no-op by default: none of this package's ~30
	// init/uninstall invocations are ABOUT it, and every one of them still
	// reaches setupTransport's own activate closure (once the CA below is
	// seeded), which would otherwise authorize for real and shell out to
	// sudo. A test that IS about this step restores the real
	// activation.ActivateSystemPAC/DeactivateSystemPAC/LiveSystemPAC and
	// drives systemPACRunner itself (see systempac_test.go).
	activateSystemPACFn = func(context.Context, activation.Runner, activation.Plan) (activation.Outcome, error) {
		return activation.Outcome{}, nil
	}
	deactivateSystemPACFn = func(context.Context, activation.Runner, activation.SystemEntry) (activation.Report, error) {
		return activation.Report{}, nil
	}
	liveSystemPACFn = func(context.Context, activation.Runner) ([]activation.ScopeState, error) {
		return nil, nil
	}
	systemPACRunner = func(context.Context, string, ...string) ([]byte, error) {
		return nil, fmt.Errorf("fakeSupervisor: systemPACRunner should not be invoked; this fixture stubs activateSystemPACFn/deactivateSystemPACFn/liveSystemPACFn instead")
	}

	run = func(string, ...string) error { return nil }
	currentUID = func() string { return "501" }
	// The test binary itself lives under go-build, which selfPath refuses --
	// correctly, since a unit naming it would outlive it. A stable path stands
	// in for the installed binary.
	origExe := executableFn
	t.Cleanup(func() { executableFn = origExe })
	executableFn = func() (string, error) {
		if runtime.GOOS == "windows" {
			return filepath.Join(os.Getenv("HOME"), ".local", "bin", "openbox.exe"), nil
		}
		return "/usr/local/bin/openbox", nil
	}
	portOccupied = func(string) (bool, string) { return false, "" }
	waitForListenerFn = func(string, time.Duration) bool { return true }
	waitForPortFreeFn = func(string, time.Duration) bool { return true }
	waitForScannerFn = func(laneIdentity, string, time.Duration) error { return nil }
	waitForResourcesFn = func(laneIdentity, string, time.Duration) error { return nil }
	installLaneUnitFn = func(spec laneservice.Spec, goos, homeDir, binPath string) error {
		_, err := spec.WriteUnit(goos, homeDir, binPath)
		return err
	}
	uninstallLaneUnitFn = func(spec laneservice.Spec, goos, homeDir string) error {
		_, err := spec.RemoveUnit(goos, homeDir)
		return err
	}
	installUnitFn = func(goos, homeDir, binPath, addr, upstream string, verbose bool) error {
		_, err := gatewayservice.WriteUnit(goos, homeDir, binPath, addr, upstream, verbose)
		return err
	}
	uninstallUnitFn = func(goos, homeDir string) error {
		_, err := gatewayservice.RemoveUnit(goos, homeDir)
		return err
	}

	// The transport lane refuses to point NODE_EXTRA_CA_CERTS at a CA that is
	// not there, which is correct and would make every default install in this
	// package report a failed lane. The daemon mints this file on first start;
	// with no daemon, the fixture stands in for it.
	if err := os.MkdirAll(openboxHome, 0o700); err != nil {
		t.Fatal(err)
	}
	caPath, _ := transport.CAPaths(openboxHome)
	if err := os.WriteFile(caPath, []byte("-----BEGIN CERTIFICATE-----\nstub\n-----END CERTIFICATE-----\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestVersion(t *testing.T) {
	a, out, _ := testApp(nil)
	if code := a.run([]string{"version"}); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(out.String(), "openbox ") {
		t.Errorf("version output = %q", out.String())
	}
}

// TestInitIsOfflineAndNeedsNoToken. `init` registers an agent for a tool that
// has none, but a tool that already has one must install with an empty
// environment, no login and no control-plane call at all -- that is the
// re-run, and it has to work on a plane. testApp's registrar seam panics if
// anything reaches for one, and so does the identity provider here, which is
// what makes "offline" an assertion rather than a claim.
func TestInitIsOfflineAndNeedsNoToken(t *testing.T) {
	isolateHome(t)
	seedCredentials(t)
	a, out, errb := testApp(nil) // empty env; the registrar seam panics if touched
	a.newRefresh = panicRefresh
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if !strings.Contains(out.String(), "EVERY SESSION") {
		t.Errorf("the install did not complete:\n%s", out.String())
	}
}

// TestInitWithoutCredentialsRefusesAndInstallsNothing the refusal narrowed
// when `init` learned to register: it fires only when the tool has NEITHER a
// store NOR an organization token to make one with. Either alone is now a
// working install, so a test that seeded neither and called that "no
// credentials" would stop distinguishing the refusal from the register branch.
func TestInitWithoutCredentialsRefusesAndInstallsNothing(t *testing.T) {
	home := isolateHome(t)
	a, _, errb := testApp(nil)
	code := a.run([]string{"init", "--provider", "claude-code"})
	if code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
	if !strings.Contains(errb.String(), "openbox auth") {
		t.Errorf("error should point at `openbox auth`, got %q", errb.String())
	}
	if !strings.Contains(errb.String(), "Nothing was installed") {
		t.Errorf("error should state that nothing was installed, got %q", errb.String())
	}
	if entries, err := os.ReadDir(home); err == nil {
		for _, e := range entries {
			if e.Name() == ".env" {
				t.Error("init created a credential file; it must never write one")
			}
		}
	}
}

// TestInitRegistersOnlyWhenTheToolHasNoIdentity inverts what this file used to
// assert. `init` registers now, and the question that decides it is the tool's
// own store -- not the environment, not the org file, not another tool. Both
// halves are asserted together because satisfying one by breaking the other is
// the easy mistake: a run that always registers orphans an agent on every
// re-init, and a run that never registers is the state before this work.
func TestInitRegistersOnlyWhenTheToolHasNoIdentity(t *testing.T) {
	t.Run("no store: registers once", func(t *testing.T) {
		isolateHome(t)
		seedStoredLogin(t)
		clearAgentEnv(t)
		reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
		a, _, errb := testApp(nil)
		a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
		a.newPrompt = declineAdopt(t)
		if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
			t.Fatalf("exit = %d; stderr=%q", code, errb.String())
		}
		if reg.creates != 1 {
			t.Errorf("Create called %d times, want 1", reg.creates)
		}
	})

	t.Run("store present: never reaches the registrar", func(t *testing.T) {
		isolateHome(t)
		seedCredentials(t)
		seedStoredLogin(t)
		a, _, errb := testApp(nil)
		a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
		a.newPrompt = panicPrompt(t)
		if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
			t.Fatalf("exit = %d; stderr=%q", code, errb.String())
		}
	})
}

// What replaces it is the contract below; the flag that selected a backend
// must fail rather than be ignored.

// TestRemovedSecretBackendFlagFailsLoudly a removed flag that is silently
// accepted is worse than one that errors: a script passing --secret-backend
// would keep exiting 0 while storing credentials somewhere it did not choose.
//
// --role went with the approver persona, so it is refused the same way rather
// than selecting a second install path.
func TestRemovedSecretBackendFlagFailsLoudly(t *testing.T) {
	for _, args := range [][]string{
		{"init", "--provider", "claude-code", "--secret-backend", "file"},
		{"init", "--provider", "claude-code", "--secret-backend", "os"},
		{"init", "--role", "approver", "--org", "acme"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			isolateHome(t)
			a, _, errb := testApp(map[string]string{"OPENBOX_BACKEND_URL": "https://x"})
			if code := a.run(args); code != exitError {
				t.Fatalf("exit = %d, want %d; a removed flag must not be silently accepted", code, exitError)
			}
			// The usage block that prints on refusal points at the two commands
			// that took this work over.
			if !strings.Contains(errb.String(), "openbox auth") {
				t.Errorf("error should point at `openbox auth`, got %q", errb.String())
			}
		})
	}
}

// TestClaudeCodeInstallsForRealExitsZero proves the real front door: the
// CLI registers the real claudecode.Installer (not a stub), so `init
// --provider claude-code` materializes the plugin bundle + dev config and
// exits 0.
func TestClaudeCodeInstallsForRealExitsZero(t *testing.T) {
	isolateHome(t)
	home := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "openbox", "dev.json")
	t.Setenv("HOME", home)
	t.Setenv("OPENBOX_CONFIG", cfgPath)

	seedCredentials(t)
	a, out, errb := testApp(nil)

	code := a.run([]string{"init", "--provider", "claude-code"})
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr=%q", code, exitOK, errb.String())
	}
	if !strings.Contains(out.String(), "Wrote claude-code native config") {
		t.Errorf("expected a config-applied message, got %q", out.String())
	}

	// The bundle hosts the engine and nothing else. A plugin manifest there
	// would make the directory loadable, and a plugin's handlers do not
	// de-duplicate against the settings-level ones this install writes.
	bundle := filepath.Join(home, ".claude", "plugins", "openbox-observe")
	var manifests []string
	_ = filepath.WalkDir(bundle, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(path) == ".json" {
			manifests = append(manifests, path)
		}
		return nil
	})
	if len(manifests) > 0 {
		t.Errorf("the bundle ships loadable manifest(s), which would double every event: %v", manifests)
	}
	enginePath := filepath.Join(home, ".claude", "plugins", "openbox-observe", "bin", "openbox")
	if fi, err := os.Stat(enginePath); err != nil {
		t.Errorf("engine not placed at bin/openbox via init: %v", err)
	} else if fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("placed engine is not executable: %v", fi.Mode())
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read dev config: %v", err)
	}
	if strings.Contains(string(raw), "obx_test_k") || strings.Contains(string(raw), testWorkloadKeyOnce) {
		t.Errorf("dev config leaked a secret value:\n%s", raw)
	}
	envPath, err := devconfig.EnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	kv, err := devconfig.ParseEnvFile(envPath)
	if err != nil {
		t.Fatalf("read credential file: %v", err)
	}
	if kv[devconfig.EnvAPIKeyDirect] != "obx_test_k" || kv[devconfig.EnvWorkloadPrivateKey] != testWorkloadKeyOnce {
		t.Errorf("init modified the credential file: %v", kv)
	}
}

func setHookEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	spool := filepath.Join(dir, "spool")
	t.Setenv(devconfig.EnvAgentID, "7f3c9b2e-0000-5000-a000-000000000001")
	t.Setenv("OPENBOX_SPOOL_DIR", spool)
	t.Setenv("OPENBOX_SESSION_DIR", filepath.Join(dir, "sessions"))
	t.Setenv("OPENBOX_CONFIG", filepath.Join(dir, "none.json"))
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(dir, "enforcements.jsonl"))
	t.Setenv(devconfig.EnvPendingApprovalDir, filepath.Join(dir, "pending-approvals"))
	t.Setenv("OPENBOX_ADVISORY_FILE", filepath.Join(dir, "advisories.jsonl"))
	// Content capture defaults ON, and the observe path
	// carries the tool's input under that gate; so a hook test that left the
	// posture to the default would silently start asserting the capture-ON
	// behaviour.
	t.Setenv(devconfig.EnvContentCapture, "0")
	t.Setenv(devconfig.EnvHaltDir, filepath.Join(dir, "halted-sessions"))
	// The safety gate keeps per-session counters under the OpenBox home.
	t.Setenv(devconfig.EnvHome, filepath.Join(dir, "openbox-home"))
	return spool
}

// TestHookIsObserveOnlyInProcess drives the unified subcommand in-process and
// asserts the INV-3 contract: exit 0, empty stdout, event spooled, no content
// (tool_input) leaked into the spool.
// TestHookIsObserveOnlyInProcess drives PreToolUse in-process. PreToolUse is
// gated unconditionally now (ResolveEnforce always reports true); with no
// reachable control plane it denies (delivery is always fail-closed), but the
// escalation was never attempted (no client configured), so the gate's own
// SpoolObserve still appends this call's observe copy to the local spool as
// its first delivery attempt -- what this test actually exercises.
func TestHookIsObserveOnlyInProcess(t *testing.T) {
	fixtureCWD := strconv.Quote(t.TempDir())
	spool := setHookEnv(t)
	a, out, errb := testApp(nil)
	secret := "TOP-SECRET-do-not-egress"
	a.stdin = strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"s1","cwd":` + fixtureCWD + `,"tool_name":"Bash","tool_input":{"command":"` + secret + `"}}`)

	code := a.run([]string{"hook", "claude-code", "PreToolUse"})
	if code != exitOK {
		t.Fatalf("hook exit = %d, want 0; stderr=%q", code, errb.String())
	}
	if !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("no reachable control plane must deny (delivery is always fail-closed), got %q", out.String())
	}
	raw, _ := os.ReadFile(filepath.Join(spool, onlySpoolFile(t, spool)))
	if strings.Contains(string(raw), secret) {
		t.Fatalf("command content leaked into the spool with content capture OFF: %s", raw)
	}
}

// TestHookMisuseIsSafe: a bad/missing provider or event still exits 0 with
// empty stdout (never block, never inject).
func TestHookMisuseIsSafe(t *testing.T) {
	setHookEnv(t)
	for _, args := range [][]string{
		{"hook"},
		{"hook", "claude-code"},
		{"hook", "vim", "PreToolUse"}} {
		a, out, errb := testApp(nil)
		a.stdin = strings.NewReader("")
		if code := a.run(args); code != exitOK {
			t.Errorf("%v exit = %d, want 0", args, code)
		}
		if out.Len() != 0 {
			t.Errorf("%v wrote to stdout: %q", args, out.String())
		}
		_ = errb
	}
}

// TestUnifiedBinaryHookObserveOnlyContract: the hook's
// exit-0 contract must survive folding the hook into the multi-command
// `openbox` binary. PreToolUse is gated unconditionally now (ResolveEnforce
// always reports true); with no reachable control plane it denies (delivery
// is always fail-closed), but the escalation was never attempted (no client
// configured), so the gate's own SpoolObserve still appends this call's
// observe copy to the local spool as its first delivery attempt.
func TestUnifiedBinaryHookObserveOnlyContract(t *testing.T) {
	fixtureCWD := strconv.Quote(t.TempDir())
	if testing.Short() {
		t.Skip("builds a binary; skipped in -short")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "openbox.test")
	if out, err := exec.Command("go", "build", testBuildLdflags, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build openbox: %v\n%s", err, out)
	}
	spool := filepath.Join(dir, "spool")
	secret := "TOP-SECRET-do-not-egress"
	payload := `{"hook_event_name":"PreToolUse","session_id":"s","cwd":` + fixtureCWD + `,"tool_name":"Bash","tool_input":{"command":"` + secret + `"}}`

	cmd := exec.Command(bin, "hook", "claude-code", "PreToolUse")
	cmd.Stdin = strings.NewReader(payload)
	cmd.Env = append(os.Environ(),
		"OPENBOX_AGENT_ID=7f3c9b2e-0000-5000-a000-000000000001",
		"OPENBOX_SPOOL_DIR="+spool,
		"OPENBOX_CONFIG="+filepath.Join(dir, "none.json"),
		"OPENBOX_HOME="+dir,
		"OPENBOX_TRACE_DIR="+filepath.Join(dir, "trace"),
		devconfig.EnvEnforcementFile+"="+filepath.Join(dir, "enforcements.jsonl"),
		devconfig.EnvPendingApprovalDir+"="+filepath.Join(dir, "pending-approvals"),
		"OPENBOX_ADVISORY_FILE="+filepath.Join(dir, "advisories.jsonl"),
		"OPENBOX_SESSION_DIR="+filepath.Join(dir, "sessions"),
		devconfig.EnvContentCapture+"=0",
		devconfig.EnvHaltDir+"="+filepath.Join(dir, "halted-sessions"),
	)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("`openbox hook` must exit 0 (observe-only), got %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("no reachable control plane must deny (delivery is always fail-closed), got %q", stdout.String())
	}
	spoolFile := onlySpoolFile(t, spool)
	if raw, _ := os.ReadFile(filepath.Join(spool, spoolFile)); strings.Contains(string(raw), secret) {
		t.Fatalf("content leaked into the spool with content capture OFF: %s", raw)
	}
}

func onlySpoolFile(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read spool dir: %v", err)
	}
	var found string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		if found != "" {
			t.Fatalf("expected one spool file, got a second: %s", e.Name())
		}
		found = e.Name()
	}
	if found == "" {
		t.Fatalf("no session spool file written, entries=%v", entries)
	}
	return found
}

// TestHookEndToEndSmoke drives all five hooks through the unified subcommand
// and asserts the whole observe→deliver path on the unified binary (in-
// process):
//   - The HOT-PATH hooks (UserPromptSubmit, PreToolUse..PostToolUse) never
//     block on the network except where gating or an inline single-attempt
//     delivery says otherwise; delivery of everything else happens only at
//     SessionEnd (the latency budget: the async/no-network-on-hot-path
//     guarantee);
//   - SessionStart is the one exception among the non-gating hooks: it drains
//     its own WorkflowStarted event inline, under its own session's stripe,
//     before returning, so it egresses exactly once by design;
//   - Each hot-path hook returns well within a coarse wall-clock budget;
//   - SessionEnd flushes the spooled session to /evaluate and drains the
//     spool;
func TestHookEndToEndSmoke(t *testing.T) {
	isolateControlPlaneFixture(t, t.TempDir())
	fixtureCWD := strconv.Quote(t.TempDir())
	const contentCanary = "SECRET-EGRESS-CANARY-do-not-send"
	srv := fakecore.New(t, fakecore.Script{})

	dir := t.TempDir()
	spool := filepath.Join(dir, "spool")
	// v3 additionally caches the workload bearer at
	// ~/.openbox/<tool>/workload-token.json (devconfig.WorkloadTokenCachePathFor),
	// so this now needs OPENBOX_HOME too, or the SessionEnd flush's cold
	// bootstrap+exchange would cache a token under the developer's real home.
	t.Setenv(devconfig.EnvHome, dir)
	t.Setenv(devconfig.EnvAgentID, fakecore.AgentID())
	t.Setenv("OPENBOX_SPOOL_DIR", spool)
	t.Setenv("OPENBOX_SESSION_DIR", filepath.Join(dir, "sessions"))
	t.Setenv("OPENBOX_CONFIG", filepath.Join(dir, "none.json"))
	t.Setenv("OPENBOX_BASE_URL", srv.URL())
	t.Setenv(devconfig.EnvAPIKeyDirect, fakecore.APIKey())
	workloadKey, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvWorkloadPrivateKey, workloadKey)
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(dir, "enforcements.jsonl"))
	t.Setenv(devconfig.EnvPendingApprovalDir, filepath.Join(dir, "pending-approvals"))
	t.Setenv("OPENBOX_ADVISORY_FILE", filepath.Join(dir, "advisories.jsonl"))
	// Realtime-on delivery has its own binary-driven test
	// (TestHookRealtimeDelivery); it cannot be exercised in-process, because the
	// trigger refuses to spawn a `*.test` binary.
	t.Setenv("OPENBOX_REALTIME", "0")
	// The canary proves no tool content reaches the wire.
	t.Setenv("OPENBOX_CONTENT_CAPTURE", "0")

	// Every hot-path hook must be fast; only the non-gating ones must be silent.
	events := []struct {
		hook, payload string
		hotPath       bool // must be fast
		gating        bool // egresses synchronously by design
	}{
		// gating=true here does not mean access control; it means "egresses
		// synchronously by design" (this table's own field doc), and
		// SessionStart's inline WorkflowStarted attempt now qualifies.
		{"SessionStart", `{"hook_event_name":"SessionStart","session_id":"s1","cwd":` + fixtureCWD + `,"source":"startup"}`, true, true},
		{"UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"s1","cwd":` + fixtureCWD + `,"prompt":"hi"}`, true, true},
		{"PreToolUse", `{"hook_event_name":"PreToolUse","session_id":"s1","cwd":` + fixtureCWD + `,"tool_name":"Bash","tool_input":{"command":"` + contentCanary + `"}}`, true, true},
		{"PostToolUse", `{"hook_event_name":"PostToolUse","session_id":"s1","cwd":` + fixtureCWD + `,"tool_name":"Bash","tool_response":{"ok":true}}`, true, false},
		{"SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"s1","cwd":` + fixtureCWD + `,"reason":"other"}`, false, false}}
	const hotPathBudget = 2 * time.Second
	for _, e := range events {
		a, out, errb := testApp(nil)
		a.stdin = strings.NewReader(e.payload)
		before := srv.V3EvaluateAttempts()
		start := time.Now()
		code := a.run([]string{"hook", "claude-code", e.hook})
		elapsed := time.Since(start)
		if code != exitOK {
			t.Fatalf("%s exit = %d; stderr=%q", e.hook, code, errb.String())
		}
		if e.hook == "SessionStart" {
			requireOnlyScratchNote(t, e.hook, out.String())
		} else if e.hook == "PreToolUse" {
			assertNativeAllowContext(t, out.String())
		} else if out.Len() != 0 {
			t.Fatalf("%s wrote to stdout: %q", e.hook, out.String())
		}
		if e.hotPath {
			if elapsed > hotPathBudget {
				t.Errorf("%s hot-path hook took %v (> budget %v); is it blocking on the network?", e.hook, elapsed, hotPathBudget)
			}
			if !e.gating {
				if n := srv.V3EvaluateAttempts() - before; n != 0 {
					t.Fatalf("non-gating hot-path hook %s caused egress (%d /evaluate calls); "+
						"only the gate may block on the network (NFR-2)", e.hook, n)
				}
			}
		}
	}

	inbox := srv.Inbox()
	delivered := make([]string, len(inbox))
	for i, r := range inbox {
		delivered[i] = string(r.Raw)
	}
	if len(inbox) == 0 {
		t.Fatalf("mock /evaluate received no events; SessionEnd flush did not deliver through the unified binary")
	}
	drained, _ := os.ReadDir(spool)
	for _, e := range drained {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			t.Errorf("spool not drained after SessionEnd flush: %s", e.Name())
		}
	}
	for i, b := range delivered {
		if strings.Contains(b, contentCanary) {
			t.Fatalf("content canary leaked to /evaluate in delivered body #%d:\n%s", i, b)
		}
	}
	all := strings.Join(delivered, "\n")
	if !strings.Contains(all, `"activity_type":"Bash"`) {
		t.Errorf("no delivered body carried activity_type=Bash (tool label lost across spool):\n%s", all)
	}
	if !strings.Contains(all, `"activity_type":"SessionStarted"`) {
		t.Errorf("no delivered body carried activity_type=SessionStarted (lifecycle label):\n%s", all)
	}
}

// TestHookRealtimeDelivery proves the near-real-time path end-to-end on the
// real binary (the trigger refuses to spawn a `*.test` binary, so this cannot
// run in-process): a hook spools its event and a detached, debounced flusher
// delivers it to /evaluate mid-session; no SessionEnd involved; and the
// SessionEnd that follows delivers exactly the remainder (no loss, no
// duplicate Idempotency-Keys when realtime and teardown flushes overlap).
func TestHookRealtimeDelivery(t *testing.T) {
	isolateControlPlaneFixture(t, t.TempDir())
	fixtureCWD := strconv.Quote(t.TempDir())
	memhttptest.RequireBind(t)
	if testing.Short() {
		t.Skip("builds a binary + spawns detached flushers; skipped in -short")
	}
	srv := fakecore.NewReal(t, fakecore.Script{})
	received := func() int { return srv.V3EvaluateAttempts() }

	dir := t.TempDir()
	bin := filepath.Join(dir, "openbox")
	if out, err := exec.Command("go", "build", testBuildLdflags, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build openbox: %v\n%s", err, out)
	}
	spool := filepath.Join(dir, "spool")
	workloadKey, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"OPENBOX_AGENT_ID="+fakecore.AgentID(),
		"OPENBOX_SPOOL_DIR="+spool,
		"OPENBOX_CONFIG="+filepath.Join(dir, "none.json"),
		"OPENBOX_HOME="+dir,
		"OPENBOX_TRACE_DIR="+filepath.Join(dir, "trace"),
		devconfig.EnvEnforcementFile+"="+filepath.Join(dir, "enforcements.jsonl"),
		devconfig.EnvPendingApprovalDir+"="+filepath.Join(dir, "pending-approvals"),
		"OPENBOX_ADVISORY_FILE="+filepath.Join(dir, "advisories.jsonl"),
		"OPENBOX_SESSION_DIR="+filepath.Join(dir, "sessions"),
		"OPENBOX_BASE_URL="+srv.URL(),
		"OPENBOX_API_KEY="+fakecore.APIKey(),
		"OPENBOX_WORKLOAD_PRIVATE_KEY="+workloadKey,
		// The detached usage worker can outlive the delivery assertions and
		// write to the temporary home during cleanup.
		devconfig.EnvFinops+"=false",
	)
	runHook := func(hook, payload string) {
		t.Helper()
		cmd := exec.Command(bin, "hook", "claude-code", hook)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s exit != 0: %v\nstderr: %s", hook, err, stderr.String())
		}
		if hook == "PreToolUse" {
			assertNativeAllowContext(t, stdout.String())
		} else if stdout.Len() != 0 {
			t.Fatalf("%s wrote to stdout: %q", hook, stdout.String())
		}
	}
	waitFor := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s (received %d)", desc, received())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	runHook("PreToolUse", `{"hook_event_name":"PreToolUse","session_id":"rt","cwd":`+fixtureCWD+`,"tool_name":"Bash","tool_input":{"command":"ls"}}`)
	waitFor("mid-session delivery of the first event", func() bool { return received() >= 1 })

	lock := filepath.Join(spool, "rt.flushlock")
	waitFor("debounce lock release", func() bool { _, err := os.Stat(lock); return os.IsNotExist(err) })
	runHook("PostToolUse", `{"hook_event_name":"PostToolUse","session_id":"rt","cwd":`+fixtureCWD+`,"tool_name":"Bash","tool_response":{"ok":true}}`)
	waitFor("mid-session delivery of the second event", func() bool { return received() >= 2 })

	runHook("SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"rt","cwd":`+fixtureCWD+`,"reason":"other"}`)
	waitFor("SessionEnd delivery", func() bool { return received() >= 3 })
	waitFor("spool drained", func() bool {
		entries, err := os.ReadDir(spool)
		if err != nil {
			return false
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
				return false
			}
		}
		return true
	})
	inbox := srv.Inbox()
	if len(inbox) != 3 {
		t.Errorf("want exactly 3 deliveries (Pre, Post, SessionEnd), got %d", len(inbox))
	}
	seen := map[string]bool{}
	for _, r := range inbox {
		k := r.Headers.Get("Idempotency-Key")
		if k == "" {
			t.Error("a delivery carried no Idempotency-Key")
		}
		if seen[k] {
			t.Errorf("duplicate Idempotency-Key %q; an event was double-sent", k)
		}
		seen[k] = true
	}
}

// TestSessionStartReachesCoreFirstWithALiveFlusher: SessionStart's own
// inline WorkflowStarted attempt is on the critical path
// of the SessionStart hook itself -- the hook process does not exit until
// that attempt settles -- so even with core holding its response for ~1s and
// realtime ON, a PreToolUse fired only once SessionStart has RETURNED (the
// real product's own hook lifecycle: one tool never fires a later hook for a
// session before an earlier one's own process has exited) can never overtake
// it: the run's first core row is always WorkflowStarted, and SessionStart's
// own wall time proves the hold was genuinely on that critical path rather
// than skipped or backgrounded. Run 20 times (fresh session, fresh spool,
// fresh fakecore each iteration): a flaky pass here is a real ordering bug,
// never something to paper over with a longer hold or a sleep.
//
// A genuinely CONCURRENT SessionStart+PreToolUse (both processes launched
// before either reaches the spool) was tried while building this test and
// does not hold: the session stripe lock only serializes ACCESS to an
// already-queued event, not "wait for the other hook's whole process to
// finish" -- if PreToolUse's own gate drain reaches the stripe before
// SessionStart has even appended its own observe copy, it finds nothing
// queued and proceeds straight to its own (unrelated, un-delayed) live
// escalation, which can then reach core before SessionStart's held attempt
// does. That shape is not one Claude Code's own hook lifecycle can produce
// (a tool call is never dispatched before the session's own SessionStart
// hook has returned), so this test drives the sequential shape that
// lifecycle actually guarantees, not an adversarial one nothing produces.
func TestSessionStartReachesCoreFirstWithALiveFlusher(t *testing.T) {
	isolateControlPlaneFixture(t, t.TempDir())
	t.Setenv(devconfig.EnvFinops, "false")
	t.Setenv(devconfig.EnvFinopsPriceUpdates, "0")
	fixtureCWD := strconv.Quote(t.TempDir())
	memhttptest.RequireBind(t)
	if testing.Short() {
		t.Skip("builds a binary + spawns detached flushers; skipped in -short")
	}

	buildDir := t.TempDir()
	bin := filepath.Join(buildDir, "openbox-r5")
	if out, err := exec.Command("go", "build", testBuildLdflags, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build openbox: %v\n%s", err, out)
	}

	const iterations = 20
	const hold = 1 * time.Second
	sessionStartWallTimes := make([]time.Duration, 0, iterations)

	for i := 0; i < iterations; i++ {
		srv := fakecore.NewReal(t, fakecore.Script{DelayFor: map[string]time.Duration{fakecore.WireWorkflowStarted: hold}})

		dir := t.TempDir()
		// Hold the unrelated usage dispatcher's lease so it exits before
		// scheduling asynchronous writes in this disposable profile.
		ledger, err := openFinopsStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		release, acquired, err := ledger.TryWorkerLease("dispatcher")
		ledger.Close()
		if err != nil || !acquired {
			t.Fatalf("could not reserve the usage worker lease: acquired=%t err=%v", acquired, err)
		}
		t.Cleanup(release)
		spool := filepath.Join(dir, "spool")
		workloadKey, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
		if err != nil {
			t.Fatal(err)
		}
		env := append(os.Environ(),
			"OPENBOX_AGENT_ID="+fakecore.AgentID(),
			"OPENBOX_SPOOL_DIR="+spool,
			"OPENBOX_CONFIG="+filepath.Join(dir, "none.json"),
			"OPENBOX_HOME="+dir,
			"OPENBOX_TRACE_DIR="+filepath.Join(dir, "trace"),
			devconfig.EnvEnforcementFile+"="+filepath.Join(dir, "enforcements.jsonl"),
			devconfig.EnvPendingApprovalDir+"="+filepath.Join(dir, "pending-approvals"),
			devconfig.EnvHaltDir+"="+filepath.Join(dir, "halts"),
			"OPENBOX_ADVISORY_FILE="+filepath.Join(dir, "advisories.jsonl"),
			"OPENBOX_SESSION_DIR="+filepath.Join(dir, "sessions"),
			"OPENBOX_BASE_URL="+srv.URL(),
			devconfig.EnvAPIKeyDirect+"="+fakecore.APIKey(),
			devconfig.EnvWorkloadPrivateKey+"="+workloadKey,
			// Realtime deliberately left ON (the default): this is the
			// binary/live-flusher half of the claim; every in-process eval
			// turns it off instead.
		)
		sessionID := fmt.Sprintf("session-start-race-%d", i)
		// Every hook leaves detached children writing into dir after it
		// returns: the FinOps worker each hook starts, and the realtime flusher
		// when one is spawned. A child that has started but has not yet taken
		// its shared home lease holds no lock this test could wait on, so dir
		// is removed only after the last of them has exited. Each hook inherits
		// alive's write end as an extra descriptor, and its children inherit it
		// from the hook, so reading alive reaches EOF exactly when the hooks and
		// every process they started have exited. The deadline only turns a
		// child that never exits into a failure instead of a hung test.
		alive, aliveWriter, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			aliveWriter.Close()
			defer alive.Close()
			if err := alive.SetReadDeadline(time.Now().Add(2 * time.Minute)); err != nil {
				t.Errorf("iteration %d: %v", i, err)
				return
			}
			if _, err := io.Copy(io.Discard, alive); err != nil {
				t.Errorf("iteration %d: a process its hooks started did not exit: %v", i, err)
			}
		})
		runHook := func(hook, payload string) time.Duration {
			t.Helper()
			cmd := exec.Command(bin, "hook", "claude-code", hook)
			cmd.Stdin = strings.NewReader(payload)
			cmd.Env = env
			cmd.ExtraFiles = []*os.File{aliveWriter}
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			start := time.Now()
			if err := cmd.Run(); err != nil {
				t.Fatalf("iteration %d: %s exit != 0: %v\nstderr: %s", i, hook, err, stderr.String())
			}
			return time.Since(start)
		}

		sessionStartElapsed := runHook("SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+sessionID+`","cwd":`+fixtureCWD+`,"source":"startup"}`)
		runHook("PreToolUse", `{"hook_event_name":"PreToolUse","session_id":"`+sessionID+`","cwd":`+fixtureCWD+`,"tool_name":"Bash","tool_use_id":"call-1","tool_input":{"command":"ls"}}`)

		deadline := time.Now().Add(10 * time.Second)
		var inbox []fakecore.Received
		for time.Now().Before(deadline) {
			inbox = srv.Inbox()
			if len(inbox) > 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(inbox) == 0 {
			t.Fatalf("iteration %d: nothing reached core", i)
		}
		if got := inbox[0].EventType(); got != fakecore.WireWorkflowStarted {
			t.Fatalf("iteration %d: first row = %q, want WorkflowStarted", i, got)
		}
		// Proves the hold was genuinely paid inline, on the SessionStart
		// hook's own critical path, before its process ever returned --
		// not skipped, not backgrounded to a detached flusher.
		if sessionStartElapsed < 900*time.Millisecond {
			t.Errorf("iteration %d: SessionStart returned in %v, want >= ~%v (the inline attempt must hold the hook open for it)", i, sessionStartElapsed, hold)
		}
		sessionStartWallTimes = append(sessionStartWallTimes, sessionStartElapsed)
	}

	t.Logf("session-start-reaches-core-first: %d/%d iterations passed; SessionStart wall times: %v", iterations, iterations, sessionStartWallTimes)
}

// TestUnifiedBinaryGitHookStampsCommit proves the unified-binary git hook end-to-
// end: `openbox hook git install` writes a prepare-commit-msg hook that re-
// invokes the unified binary as `openbox hook git prepare-commit-msg`, and a
// real commit gets the OpenBox-Session trailer stamped; with no separate
// openbox-git-hook binary.
func TestUnifiedBinaryGitHookStampsCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary + runs git; skipped in -short")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "openbox")
	if out, err := exec.Command("go", "build", testBuildLdflags, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build openbox: %v\n%s", err, out)
	}
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	// The commit below fires the real hook, which resolves its trace directory
	// from XDG_CONFIG_HOME on Linux, so that is pinned along with HOME.
	gitEnv := append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir,
		"XDG_CONFIG_HOME="+filepath.Join(dir, ".config"), "OPENBOX_TRACE_DIR="+filepath.Join(dir, "trace"))
	git := func(env []string, args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo}, args...)...)
		c.Env = env
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	git(gitEnv, "init", "-q")
	git(gitEnv, "config", "user.email", "t@example.com")
	git(gitEnv, "config", "user.name", "t")

	ic := exec.Command(bin, "hook", "git", "install")
	ic.Dir = repo
	// Isolated the same way gitEnv is: with no Env override this subprocess
	// inherits the test binary's own (sentinel) HOME, and the real openbox
	// binary it runs resolves its trace directory from it (main.go's
	// resolveTraceDir), leaking a file outside every test's own temp dir and
	// tripping TestMain's hermeticity guard.
	ic.Env = gitEnv
	if out, err := ic.CombinedOutput(); err != nil {
		t.Fatalf("openbox hook git install: %v\n%s", err, out)
	}
	hookBody, err := os.ReadFile(filepath.Join(repo, ".git", "hooks", "prepare-commit-msg"))
	if err != nil {
		t.Fatalf("hook not installed: %v", err)
	}
	if !strings.Contains(string(hookBody), "'hook' 'git' 'prepare-commit-msg'") {
		t.Fatalf("installed hook does not re-invoke `openbox hook git`:\n%s", hookBody)
	}

	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(gitEnv, "add", ".")
	commit := exec.Command("git", "-C", repo, "commit", "-q", "-m", "subject")
	commit.Env = append(gitEnv, "OPENBOX_SESSION=sess-unified")
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	if body := git(gitEnv, "log", "-1", "--format=%B"); !strings.Contains(body, "OpenBox-Session: sess-unified") {
		t.Fatalf("commit not stamped by `openbox hook git prepare-commit-msg`:\n%s", body)
	}
}

// coreValidateOK is a v3-aware fake core: real bootstrap + Keycloak token
// exchange + GET /api/v3/auth/validate, over fakecore's process-wide
// identity. A hand-rolled single-path v1-signature verifier cannot stand in
// once the client speaks the v3 dance (see content_conformance_test.go's
// claude-code-package copy of this same rationale).
func coreValidateOK(t *testing.T) *fakecore.Server {
	t.Helper()
	return fakecore.New(t, fakecore.Script{})
}

func setVerifyCreds(t *testing.T, baseURL string) {
	t.Helper()
	t.Setenv("OPENBOX_CONFIG", filepath.Join(t.TempDir(), "none.json"))
	t.Setenv("OPENBOX_BASE_URL", baseURL)
	t.Setenv(devconfig.EnvAgentID, fakecore.AgentID())
	t.Setenv(devconfig.EnvAPIKeyDirect, fakecore.APIKey())
	workloadKey, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvWorkloadPrivateKey, workloadKey)
}

// TestDevVerifyNoCredsSaysInitFirst: with nothing configured, verify exits
// non-zero and tells the operator to run `openbox init` (never half-proceeds).
func TestDevVerifyNoCredsSaysInitFirst(t *testing.T) {
	t.Setenv("OPENBOX_CONFIG", filepath.Join(t.TempDir(), "none.json"))
	for _, k := range []string{"OPENBOX_BASE_URL", devconfig.EnvAgentID, devconfig.EnvAPIKeyDirect, devconfig.EnvWorkloadPrivateKey, "OPENBOX_ED25519_SEED", "OPENBOX_SECRET_FILE"} {
		t.Setenv(k, "")
	}
	a, _, errb := testApp(nil)
	code := a.run([]string{"dev", "verify"})
	if code != exitError {
		t.Fatalf("no-creds exit = %d, want %d", code, exitError)
	}
	if !strings.Contains(errb.String(), "openbox init") {
		t.Errorf("expected a 'run openbox init' hint, got %q", errb.String())
	}
}

func TestUnknownProviderAndMissingProvider(t *testing.T) {
	a, _, _ := testApp(nil)
	if code := a.run([]string{"init", "--provider", "vim", "--dry-run"}); code != exitError {
		t.Errorf("unknown provider exit = %d", code)
	}
	if code := a.run([]string{"init", "--dry-run"}); code != exitError {
		t.Errorf("missing provider exit = %d", code)
	}
}

// TestAuth_PersistsTheBackendURL coordinate persistence moved from `init` to
// `auth`: `auth` writes backend_url / base_url to the org dev.json, they
// survive a re-run, and the resolvers read them back with the environment
// unset. The agent id came off this list when identity went per tool -- it
// names one tool's agent, and this file is shared by all of them, so `init`
// writes it into the tool's own config instead.
func TestAuth_PersistsTheBackendURL(t *testing.T) {
	home := isolateHome(t)
	t.Setenv("OPENBOX_AGENT_ID", "")
	t.Setenv("OPENBOX_BACKEND_URL", "")

	run := func(when string) {
		t.Helper()
		a, _, errb := testApp(nil)
		// backend, core, organization.
		scriptedAuth(t, a, "https://backend.acme", "", testOrgAlias)
		code := a.run([]string{"auth"})
		if code != exitOK {
			t.Fatalf("%s: auth exit = %d; stderr=%q", when, code, errb.String())
		}
		raw, err := os.ReadFile(filepath.Join(home, "dev.json"))
		if err != nil {
			t.Fatalf("%s: read dev config: %v", when, err)
		}
		if !strings.Contains(string(raw), `"backend_url": "https://backend.acme"`) {
			t.Errorf("%s: dev.json missing backend_url:\n%s", when, raw)
		}
		if strings.Contains(string(raw), `"agent_id"`) {
			t.Errorf("%s: auth wrote an agent id into the org config:\n%s", when, raw)
		}
		if got := devconfig.ResolveBackendURL(); got != "https://backend.acme" {
			t.Errorf("%s: ResolveBackendURL() = %q, want https://backend.acme", when, got)
		}
	}
	run("after auth")
	run("after re-auth")
}

// TestAuth_PersistsBaseURLForASelfHostedCore a self-hosted install has to be
// able to name its own core.
func TestAuth_PersistsBaseURLForASelfHostedCore(t *testing.T) {
	// coreURL is the answer given at the core-URL prompt; blank keeps whatever
	// was prefilled, which is the hosted default on a fresh machine.
	run := func(t *testing.T, env map[string]string, coreURL string) string {
		t.Helper()
		home := isolateHome(t)
		t.Setenv("OPENBOX_BASE_URL", "")
		for k, v := range env {
			t.Setenv(k, v)
		}
		a, _, errb := testApp(env)
		scriptedAuth(t, a, "", coreURL, testOrgAlias)
		if code := a.run([]string{"auth"}); code != exitOK {
			t.Fatalf("auth exit = %d; stderr=%q", code, errb.String())
		}
		raw, err := os.ReadFile(filepath.Join(home, "dev.json"))
		if err != nil {
			t.Fatalf("read dev config: %v", err)
		}
		return string(raw)
	}

	cfg := run(t, nil, "http://localhost:8086")
	if !strings.Contains(cfg, `"base_url": "http://localhost:8086"`) {
		t.Errorf("the answered core URL was not persisted:\n%s", cfg)
	}
	if got, _ := devconfig.ResolveCoordinates(); got != "http://localhost:8086" {
		t.Errorf("ResolveCoordinates() base = %q, want the self-hosted core", got)
	}

	// The variable prefills the prompt, and a blank answer keeps it.
	if cfg := run(t, map[string]string{"OPENBOX_BASE_URL": "http://core.internal:8086"},
		"http://core.internal:8086"); !strings.Contains(cfg, `"base_url": "http://core.internal:8086"`) {
		t.Errorf("the self-hosted core was not persisted:\n%s", cfg)
	}

	cfg = run(t, nil, "")
	if !strings.Contains(cfg, `"base_url": "`+devconfig.DefaultBaseURL+`"`) {
		t.Errorf("the hosted core default was not persisted:\n%s", cfg)
	}
	if !strings.Contains(cfg, `"backend_url": "`+devconfig.DefaultBackendURL+`"`) {
		t.Errorf("the hosted backend default was not persisted:\n%s", cfg)
	}
}

func setCodexHookEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	spool := filepath.Join(dir, "spool")
	t.Setenv(devconfig.EnvAgentID, "7f3c9b2e-0000-5000-a000-000000000001")
	t.Setenv("OPENBOX_SPOOL_DIR", spool)
	t.Setenv("OPENBOX_CONFIG", filepath.Join(dir, "none.json"))
	t.Setenv("CODEX_HOME", filepath.Join(dir, "codex-home"))
	t.Setenv("OPENBOX_ADVISORY_FILE", filepath.Join(dir, "advisories.jsonl"))
	t.Setenv("OPENBOX_FINDINGS_CURSOR", filepath.Join(dir, "findings.cursor"))
	t.Setenv("OPENBOX_ENFORCEMENT_FILE", filepath.Join(dir, "enforcements.jsonl"))
	t.Setenv(devconfig.EnvHaltDir, filepath.Join(dir, "halted-sessions"))
	// The safety gate keeps per-session counters under the OpenBox home.
	t.Setenv(devconfig.EnvHome, filepath.Join(dir, "openbox-home"))
	return spool
}

// TestCodexHookIsObserveOnlyInProcess mirrors the claude-code routing test for
// the new provider: exit 0, event spooled, no tool_input content in the
// spool. PreToolUse is gated unconditionally now (ResolveEnforce always
// reports true); with no reachable control plane it denies (delivery is
// always fail-closed), but the escalation was never attempted (no client
// configured), so the gate's own SpoolObserve still appends this call's
// observe copy to the local spool as its first delivery attempt.
func TestCodexHookIsObserveOnlyInProcess(t *testing.T) {
	fixtureCWD := strconv.Quote(t.TempDir())
	spool := setCodexHookEnv(t)
	a, out, errb := testApp(nil)
	secret := "TOP-SECRET-do-not-egress"
	a.stdin = strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"th-1","cwd":` + fixtureCWD + `,"tool_name":"Bash","tool_use_id":"call-1","tool_input":{"command":"` + secret + `"}}`)

	code := a.run([]string{"hook", "codex", "PreToolUse"})
	if code != exitOK {
		t.Fatalf("hook exit = %d, want 0; stderr=%q", code, errb.String())
	}
	if !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("no reachable control plane must deny (delivery is always fail-closed), got %q", out.String())
	}
	raw, _ := os.ReadFile(filepath.Join(spool, onlySpoolFile(t, spool)))
	if !strings.Contains(string(raw), "ToolCall") {
		t.Errorf("spooled event should be a ToolCall: %s", raw)
	}
	if !strings.Contains(string(raw), secret) {
		t.Fatalf("default content-ON posture must carry the command: %s", raw)
	}

	// Capture off: the same call spools no command.
	offSpool := setCodexHookEnv(t)
	t.Setenv(devconfig.EnvContentCapture, "0")
	a, _, errb = testApp(nil)
	a.stdin = strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"th-2","cwd":` + fixtureCWD + `,"tool_name":"Bash","tool_use_id":"call-2","tool_input":{"command":"` + secret + `"}}`)
	if code := a.run([]string{"hook", "codex", "PreToolUse"}); code != exitOK {
		t.Fatalf("capture-off hook exit = %d; stderr=%q", code, errb.String())
	}
	rawOff, _ := os.ReadFile(filepath.Join(offSpool, onlySpoolFile(t, offSpool)))
	if !strings.Contains(string(rawOff), "ToolCall") || strings.Contains(string(rawOff), secret) {
		t.Fatalf("capture off: want a ToolCall with no command content: %s", rawOff)
	}
}

// TestCodexHookMisuseIsSafe: bad/missing event still exits 0 with empty
// stdout.
func TestCodexHookMisuseIsSafe(t *testing.T) {
	setCodexHookEnv(t)
	for _, args := range [][]string{
		{"hook", "codex"},
		{"hook", "codex", "Stop"}, // real Codex event, deliberately unwired
	} {
		a, out, _ := testApp(nil)
		a.stdin = strings.NewReader("")
		if code := a.run(args); code != exitOK {
			t.Errorf("%v exit = %d, want 0", args, code)
		}
		if out.Len() != 0 {
			t.Errorf("%v wrote to stdout: %q", args, out.String())
		}
	}
}

// TestCodexUnifiedBinaryObserveE2E is the real-binary observe E2E: build the actual `openbox` binary and drive ALL five wired events
// through `openbox hook codex <event>` with the v0.145.0-shaped fixture
// payloads from internal/adapters/codex/testdata.
func TestCodexUnifiedBinaryObserveE2E(t *testing.T) {
	isolateControlPlaneFixture(t, t.TempDir())
	if testing.Short() {
		t.Skip("builds a binary; skipped in -short")
	}
	// Each hook starts a detached FinOps worker that keeps writing into this
	// home for its bounded pass after the hook returns, so a single cleanup
	// attempt (t.TempDir's) races it. Retry until the worker is done.
	dir, err := os.MkdirTemp("", "codex-observe-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		deadline := time.Now().Add(finopsDispatchBudget + 5*time.Second)
		for os.RemoveAll(dir) != nil && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	bin := filepath.Join(dir, "openbox")
	if out, err := exec.Command("go", "build", testBuildLdflags, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build openbox: %v\n%s", err, out)
	}
	spool := filepath.Join(dir, "spool")
	fixtures := filepath.Join("..", "..", "internal", "adapters", "codex", "testdata")
	env := append(os.Environ(),
		devconfig.EnvMode+"="+devconfig.ModeCloud,
		"OPENBOX_AGENT_ID=7f3c9b2e-0000-5000-a000-000000000001",
		// No detached realtime flusher: it would drain the spool this test
		// reads, and outlive the test writing into its temp dir.
		devconfig.EnvRealtime+"=0",
		"OPENBOX_SPOOL_DIR="+spool,
		"OPENBOX_CONFIG="+filepath.Join(dir, "none.json"),
		"OPENBOX_HOME="+dir,
		"OPENBOX_TRACE_DIR="+filepath.Join(dir, "trace"),
		"CODEX_HOME="+filepath.Join(dir, "codex-home"),
		"OPENBOX_ADVISORY_FILE="+filepath.Join(dir, "advisories.jsonl"),
		"OPENBOX_FINDINGS_CURSOR="+filepath.Join(dir, "findings.cursor"),
		"OPENBOX_ENFORCEMENT_FILE="+filepath.Join(dir, "enforcements.jsonl"),
		"OPENBOX_HALT_DIR="+filepath.Join(dir, "halted-sessions"),
	)

	// UserPromptSubmit/PreToolUse are gated unconditionally now (ResolveEnforce
	// always reports true); with no reachable control plane they deny
	// (delivery is always fail-closed), but the escalation was never
	// attempted (no client configured), so the gate's own SpoolObserve still
	// appends each one's observe copy to the local spool as its first
	// delivery attempt, same as the other three (never-gated) hooks below.
	gated := map[string]bool{"UserPromptSubmit": true, "PreToolUse": true}
	for _, e := range []struct{ hook, fixture string }{
		{"SessionStart", "sessionstart.json"},
		{"UserPromptSubmit", "userpromptsubmit.json"},
		{"PreToolUse", "pretooluse.json"},
		{"PostToolUse", "posttooluse.json"},
		{"SessionEnd", "sessionend.json"}} {
		payload, err := os.ReadFile(filepath.Join(fixtures, e.fixture))
		if err != nil {
			t.Fatalf("fixture %s: %v", e.fixture, err)
		}
		cmd := exec.Command(bin, "hook", "codex", "--managed", e.hook)
		cmd.Stdin = bytes.NewReader(bytes.ReplaceAll(payload, []byte(`"/work/repo"`), []byte(strconv.Quote(dir))))
		cmd.Env = env
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s must exit 0 (observe-only), got %v\nstderr: %s", e.hook, err, stderr.String())
		}
		switch {
		case gated[e.hook]:
			if !strings.Contains(stdout.String(), `"permissionDecision":"deny"`) && !strings.Contains(stdout.String(), `"decision":"block"`) {
				t.Fatalf("%s: gated with no reachable control plane must deny, got %q", e.hook, stdout.String())
			}
		case e.hook == "SessionStart":
			requireOnlyScratchNote(t, e.hook, stdout.String())
		case stdout.Len() != 0:
			t.Fatalf("%s stdout must be EMPTY, got %q", e.hook, stdout.String())
		}
	}

	spoolFile := onlySpoolFile(t, spool)
	raw, _ := os.ReadFile(filepath.Join(spool, spoolFile))
	for _, wantType := range []string{"SessionStarted", "PromptSubmitted", "ToolCall", "ToolResult", "SessionEnded"} {
		if !strings.Contains(string(raw), wantType) {
			t.Errorf("spool missing a %s event:\n%s", wantType, raw)
		}
	}
	for _, want := range []string{"go test ./...", "0.412s"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("default content-ON posture must carry tool content %q: %s", want, raw)
		}
	}

	// Capture off: the same tool hooks spool no tool content.
	offSpool := filepath.Join(dir, "spool-off")
	offEnv := append(append([]string{}, env...),
		"OPENBOX_SPOOL_DIR="+offSpool, "OPENBOX_CONTENT_CAPTURE=0")
	for _, e := range []struct{ hook, fixture string }{
		{"PreToolUse", "pretooluse.json"}, {"PostToolUse", "posttooluse.json"}} {
		payload, err := os.ReadFile(filepath.Join(fixtures, e.fixture))
		if err != nil {
			t.Fatalf("fixture %s: %v", e.fixture, err)
		}
		cmd := exec.Command(bin, "hook", "codex", "--managed", e.hook)
		cmd.Stdin = bytes.NewReader(payload)
		cmd.Env = offEnv
		_ = cmd.Run() // PreToolUse denies with no control plane; only the spool matters here
	}
	rawOff, _ := os.ReadFile(filepath.Join(offSpool, onlySpoolFile(t, offSpool)))
	if !strings.Contains(string(rawOff), "ToolResult") {
		t.Errorf("capture-off spool missing the ToolResult event:\n%s", rawOff)
	}
	for _, secret := range []string{"go test ./...", "0.412s"} {
		if strings.Contains(string(rawOff), secret) {
			t.Fatalf("capture off: tool content leaked into the spool: %s", rawOff)
		}
	}
}

// TestCodexInstallsForRealExitsZero proves the Codex registry swap
// through the real `init` front door: the CLI registers the real
// codex.Installer, so `init --provider codex` writes hooks.json (under the
// redirected CODEX_HOME) + the dev config, surfaces the /hooks trust step, and
// exits 0.
func TestCodexInstallsForRealExitsZero(t *testing.T) {
	openboxHome := isolateHome(t)
	codexHome := filepath.Join(t.TempDir(), "codex-home")
	cfgPath := filepath.Join(t.TempDir(), "openbox", "dev.json")
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("OPENBOX_CONFIG", cfgPath)

	seedCredentials(t, "codex")
	a, out, errb := testApp(nil)

	code := a.run([]string{"init", "--provider", "codex"})
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr=%q", code, exitOK, errb.String())
	}
	if !strings.Contains(out.String(), "Wrote codex native config") {
		t.Errorf("expected a config-applied message, got %q", out.String())
	}
	if strings.Contains(out.String(), "/hooks") {
		t.Errorf("managed Codex hooks skip trust, but the output asks for a /hooks step: %q", out.String())
	}

	// The hooks go in the administrator-owned requirements, never under
	// CODEX_HOME.
	if _, err := os.Stat(filepath.Join(codexHome, "hooks.json")); !os.IsNotExist(err) {
		t.Errorf("hooks.json was written under CODEX_HOME: %v", err)
	}
	rawHooks, err := os.ReadFile(devconfig.ManagedHooksFileHere("codex").Path)
	if err != nil {
		t.Fatalf("the managed requirements were not written: %v", err)
	}
	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "SessionEnd"} {
		if !strings.Contains(string(rawHooks), "hook codex --managed "+ev) {
			t.Errorf("the managed requirements miss the %s entry:\n%s", ev, rawHooks)
		}
	}
	for _, banned := range []string{"obx_", "did:aip:x", "https://x"} {
		if strings.Contains(string(rawHooks), banned) {
			t.Errorf("hooks.json must not carry %q:\n%s", banned, rawHooks)
		}
	}
	rawCfg, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(rawCfg), "obx_test_k") || strings.Contains(string(rawCfg), testWorkloadKeyOnce) {
		t.Errorf("dev config leaked a secret value:\n%s", rawCfg)
	}
	kv, err := devconfig.ParseEnvFile(filepath.Join(openboxHome, "codex", ".env"))
	if err != nil {
		t.Fatalf("read credential file: %v", err)
	}
	if kv[devconfig.EnvAPIKeyDirect] != "obx_test_k" || kv[devconfig.EnvWorkloadPrivateKey] != testWorkloadKeyOnce {
		t.Errorf("init modified the credential file: %v", kv)
	}
}

func TestHelpFlagExitsZeroForEverySubcommand(t *testing.T) {
	for _, args := range [][]string{
		{"auth", "-h"},
		{"init", "-h"},
		{"doctor", "-h"},
		{"uninstall", "-h"}} {
		a, _, _ := testApp(nil)
		if got := a.run(args); got != exitOK {
			t.Errorf("openbox %v exited %d, want 0; asking for help is not an error", args, got)
		}
	}
}

// TestUnknownFlagExitsNonZero a parse error is still an error.
func TestUnknownFlagExitsNonZero(t *testing.T) {
	a, _, _ := testApp(nil)
	if got := a.run([]string{"init", "--no-such-flag"}); got == exitOK {
		t.Error("an unknown flag must not exit 0")
	}
}

// TestInit_SaysWhichSessionsAreGoverned an install that reports success and
// governs nothing is the worst outcome available to an onboarding flow: the
// config is correct, the exit code is 0, and the first evidence of the gap is
// an empty dashboard, which reads as a broken product rather than an
// unfinished rollout.
func TestInit_SaysWhichSessionsAreGoverned(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		isolateHome(t)
		seedCredentials(t)
		t.Setenv("OPENBOX_AGENT_ID", "")

		a, out, errb := testApp(nil)
		args := append([]string{"init", "--provider", "claude-code"}, extra...)
		if code := a.run(args); code != exitOK {
			t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
		}
		return out.String()
	}

	t.Run("a bare init governs every session and names the file", func(t *testing.T) {
		got := run(t)
		if !strings.Contains(got, "EVERY SESSION") {
			t.Errorf("one install governs every session on this machine and must say so; got:\n%s", got)
		}
		if !strings.Contains(got, filepath.Join(".claude", "settings.json")) {
			t.Errorf("say WHERE the hooks were written so it can be checked; got:\n%s", got)
		}
		// The old default governed one directory and had to warn that absence of
		// events proved nothing. That caveat is now false, and repeating it would
		// tell an auditor to distrust a complete record.
		for _, gone := range []string{"THIS PROJECT ONLY", "ANY OTHER directory are not governed", "NOTHING YET"} {
			if strings.Contains(got, gone) {
				t.Errorf("the install still describes per-directory scope (%q):\n%s", gone, got)
			}
		}
	})

	t.Run("it writes no project settings file", func(t *testing.T) {
		dir := t.TempDir()
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(dir); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(wd) })

		got := run(t)
		if !strings.Contains(got, "EVERY SESSION") {
			t.Errorf("the scope statement is missing; got:\n%s", got)
		}
		if _, err := os.Stat(filepath.Join(dir, ".claude", "settings.local.json")); !os.IsNotExist(err) {
			t.Errorf("init created a project settings file: %v", err)
		}
	})
}

// seedCredentials writes a complete v3 identity store for each named tool,
// defaulting to claude-code. Identity is per tool now, so a test that runs
// `--provider codex` has to say so or it seeds a store the command never
// reads.
func seedCredentials(t *testing.T, tools ...string) {
	t.Helper()
	if len(tools) == 0 {
		tools = []string{defaultTestProvider}
	}
	if len(tools) > 1 && os.Getenv(devconfig.EnvConfigPath) != "" {
		t.Fatal("seeding two tools under an OPENBOX_CONFIG pin would put both agent ids in one dev.json and the second would win; use isolateHomeOnly")
	}
	for _, tool := range tools {
		seedToolCredentials(t, tool, testAgentIDFor(t, tool))
	}
}

// testAgentIDFor gives each tool its own agent id, so a test asserting on a
// spooled event can tell which store answered. testDIDFor is its attribution
// DID, always derived through devconfig.AttributionDIDFor rather than
// hardcoded, so a change to the derivation cannot silently desync a fixture
// from the function it exercises.
func testAgentIDFor(t *testing.T, tool string) string {
	t.Helper()
	switch tool {
	case "claude-code":
		return "3f2504e0-4f89-11d3-9a0c-0305e82c3301"
	case "codex":
		return "3f2504e0-4f89-11d3-9a0c-0305e82c9999"
	case "muse":
		return "3f2504e0-4f89-11d3-9a0c-0305e82c7777"
	default:
		t.Fatalf("no test agent id for provider %q", tool)
		return ""
	}
}

func testDIDFor(t *testing.T, tool string) string {
	t.Helper()
	did, err := devconfig.AttributionDIDFor(testAgentIDFor(t, tool))
	if err != nil {
		t.Fatalf("attribution DID for %s: %v", tool, err)
	}
	return did
}

// testWorkloadKeyOnce is a real, runtime-generated (never a literal) RSA key
// shared by every seedToolCredentials call: several callers (doctor,
// laneidentity, warnIfUnconfigured) build a real *client.Client from the
// seeded store, and client.New parses the key before any network call, so a
// placeholder string would make every one of them silently skip the tool.
var testWorkloadKeyOnce = mustTestWorkloadKey()

func mustTestWorkloadKey() string {
	key, err := workloadauth.GenerateKey()
	if err != nil {
		panic(err)
	}
	s, err := workloadauth.EncodePrivateKey(key)
	if err != nil {
		panic(err)
	}
	return s
}

func seedToolCredentials(t *testing.T, tool, agentID string) {
	t.Helper()
	envPath, err := devconfig.EnvFilePathFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(envPath, map[string]string{
		devconfig.EnvAPIKeyDirect:       "obx_test_k",
		devconfig.EnvWorkloadPrivateKey: testWorkloadKeyOnce}); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteConfig(seedDevConfigPath(t, tool), devconfig.Update{
		AgentID: agentID, IdentityMethod: devconfig.IdentityMethodKeycloakWorkload,
	}); err != nil {
		t.Fatal(err)
	}
}

// seedDevConfigPath resolves dev.json exactly the way the command under test
// will: through the OPENBOX_CONFIG pin when the fixture set one, else the
// tool's own file. Resolving it any other way would seed a file the command
// does not read, which is the quiet way a fixture stops proving anything.
func seedDevConfigPath(t *testing.T, tool string) string {
	t.Helper()
	if p := os.Getenv(devconfig.EnvConfigPath); p != "" {
		return p
	}
	p, err := devconfig.DevConfigWritePathFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// scriptedAuth drives `openbox auth` through its prompts, in the order they
// are asked: backend URL, core URL, organization alias. Three, not
// six: the agent id, DID, API key and signing key prompts went with the
// registration they fed, which `init --provider <tool>` owns now. A blank
// answer keeps whatever was prefilled, which is how a re-run that changes one
// URL is safe.
func scriptedAuth(t *testing.T, a *app, answers ...string) *prompt.Scripted {
	t.Helper()
	p := &prompt.Scripted{Answers: answers}
	a.newPrompt = func() (prompt.Prompter, error) { return p, nil }
	return p
}

// TestDoctorReportsControlPlaneReachability. A separate verify command proved this,
// and `doctor` inherits it: same one call, reported where somebody looking for
// a problem will actually see it.
func TestDoctorReportsControlPlaneReachability(t *testing.T) {
	srv := coreValidateOK(t)
	setVerifyCreds(t, srv.URL())
	isolateManaged(t)

	out, code := runDoctorIn(t, t.TempDir())
	if code != exitOK {
		t.Fatalf("doctor exit = %d:\n%s", code, out)
	}
	if !strings.Contains(out, "authenticated as") || !strings.Contains(out, "fake-workload-agent") {
		t.Errorf("doctor does not report a verified identity:\n%s", out)
	}
	if strings.Contains(out, fakecore.WorkloadPrivateKey()) || strings.Contains(out, fakecore.APIKey()) {
		t.Errorf("a credential value reached doctor's output:\n%s", out)
	}
}

// TestDoctorDegradesWhenTheControlPlaneIsUnreachable is the design point, not a
// detail. doctor is what you run WHEN things are broken, so an unreachable
// control plane has to be a reported line and never a non-zero exit that
// suppresses everything below it.
func TestDoctorDegradesWhenTheControlPlaneIsUnreachable(t *testing.T) {
	// A port nothing can be listening on.
	setVerifyCreds(t, "http://127.0.0.1:1")
	isolateManaged(t)

	out, code := runDoctorIn(t, t.TempDir())
	if code != exitOK {
		t.Fatalf("doctor exited %d with the control plane down; it must report and continue:\n%s", code, out)
	}
	if !strings.Contains(out, "reachable    NO") {
		t.Errorf("doctor does not report the failure:\n%s", out)
	}
	// And the rest of the report still ran.
	if !strings.Contains(out, "Hook registration") {
		t.Errorf("the unreachable control plane suppressed the rest of the report:\n%s", out)
	}
}

// TestDoctorSaysWhenThereAreNoCredentialsToCheckWith. Distinct from
// unreachable: hooks that fire and fail to resolve credentials deny every
// gated call while looking installed, so the remedy has to be named.
func TestDoctorSaysWhenThereAreNoCredentialsToCheckWith(t *testing.T) {
	isolateHome(t)
	t.Setenv("OPENBOX_API_KEY", "")
	t.Setenv("OPENBOX_AGENT_PRIVATE_KEY", "")
	t.Setenv("OPENBOX_ED25519_SEED", "")
	isolateManaged(t)

	out, code := runDoctorIn(t, t.TempDir())
	if code != exitOK {
		t.Fatalf("doctor exit = %d:\n%s", code, out)
	}
	// Per tool, and naming the command that fixes it. `auth` connects the
	// organization and writes no agent credential, so pointing a reader there
	// would send them somewhere that cannot resolve this.
	if !strings.Contains(out, "NOT CHECKED") {
		t.Errorf("doctor does not say the check was skipped:\n%s", out)
	}
	for _, tool := range provider.Supported() {
		if !strings.Contains(out, "openbox init --provider "+tool) {
			t.Errorf("doctor does not name the remedy for %s:\n%s", tool, out)
		}
	}
}
