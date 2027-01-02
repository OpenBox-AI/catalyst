// Command openbox is the developer-runtime governance CLI.
package main

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"

	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/muse"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devinit"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

var version = "0.1.0-dev"

// resolveTraceDir is trace.SetDir's argument, computed exactly once at
// process start: the env var wins (a daemon carries it because it has no
// $HOME; see laneUnitEnv), else the same per-machine config directory every
// other coordinate resolves under.
func resolveTraceDir(getenv func(string) string) string {
	if dir := getenv(trace.EnvDir); dir != "" {
		return dir
	}
	return filepath.Join(devconfig.ConfigDir(), "trace")
}

const (
	exitOK    = 0
	exitError = 1
)

type app struct {
	// Set only by the validated Windows scanner task dispatcher.
	storageTaskHome string
	managedRelay    bool
	// cloudCheck is the connector's own check of a cloud thread's action.
	cloudCheck bool
	// relayCleanupErr is why the last deactivateSystemPAC left the Relay in
	// place without an administrator step to finish it.
	relayCleanupErr error
	// Only the transaction runner can defer init's hooks to the combined administrator step.
	desktopSetup *setuptransaction.State
	// The lifecycle record held under the protection lock, for uninstall
	// and its administrator continuation.
	protection *protectionRecord
	// Windows cannot unlink a file while our own transfer or protection lock
	// is open. Only the confirmed, final home removal releases these early.
	uninstallLocks []uninstallLock
	ruleClient     *lms.Client
	// providerChecks is this run's provider check, fresh and reused, made
	// at most once each so one document never runs the provider CLIs twice.
	providerChecks map[bool][]lms.ProviderStatus
	stdout, stderr io.Writer
	stdin          io.Reader
	// getenv is for reporting which variables are set -- the shadow warnings,
	// the attestation markers, doctor's "in effect" line. Credential and token
	// RESOLUTION deliberately does not go through it: those read the real
	// environment through devconfig, because that is what the runtime reads,
	// and a gate asking a different source than the resolver is how an install
	// ends up accepting an identity the resolver cannot find.
	getenv       func(string) string
	newRegistrar func(baseURL, credential, clientID string) devinit.Registrar
	// newPrompt is the seam `auth` reaches the terminal through. One seam, not
	// two: the terminal REQUIREMENT and the prompter are the same decision, and
	// a test that could supply answers but not get past RequireTerminal could
	// not drive the command at all.
	newPrompt func() (prompt.Prompter, error)
	// newLogin, newRefresh and newRevoke reach the deployment's identity
	// provider: `auth`'s one device login, `init`'s headless exchange of the
	// stored login for a bearer, and revocation of a replaced login. Seams so
	// no test reaches a real identity provider.
	newLogin   func(ctx context.Context, backendURL, org string) (*devicelogin.Result, error)
	newRefresh func(ctx context.Context, backendURL, org, refreshToken string) (*devicelogin.Result, error)
	newRevoke  func(ctx context.Context, backendURL, refreshToken string) error
	// newOrgReview reads the organization's review with a user bearer (`auth --review`).
	newOrgReview func(ctx context.Context, backendURL, bearer string) (*backend.OrgReview, error)
	// newStepUpLogin is `init`'s browser login at the acr level an MFA policy
	// names, the one login that can carry a second factor.
	newStepUpLogin func(ctx context.Context, backendURL, org string, s devicelogin.StepUp) (*devicelogin.Result, error)
	// newWorkloadKey generates the RSA key a fresh v3 registration proves
	// possession of; nil in production, which devinit.Deps.GenerateKey reads
	// as "use workloadauth.GenerateKey". The seam exists for a test that must
	// prove the registered key is the one a hook run afterward actually
	// signs with (e.g. against a fake core with its own fixed identity).
	newWorkloadKey func() (*rsa.PrivateKey, error)

	gatewayReady func(net.Addr)
	gatewayCtx   context.Context

	telemetryReady func(addr string)
	telemetryCtx   context.Context
	// telemetryDrained gets the queues once shutdown stopped waiting for them.
	telemetryDrained func([]shutdownCloser)

	transportReady func(addr string)
	transportCA    func(string) (*transport.CA, error)
	transportCtx   context.Context

	// Machine mode (machineinput.go): set by run for `auth`, `init` and
	// `uninstall` with --json, before dispatch, so every seam and helper reads
	// the decision from here rather than from os.Args.
	machine bool
	// mw writes the event stream to the real stdout; a.stdout is stderr then.
	mw *machine.Writer
	// machineIn is the stdin answer object, read once on first use.
	machineIn *machineInput
	// machineFail is the first machine-mode error reported through errorf.
	machineFail *machineInputError
	// resultFields are the fields of the run's closing result event.
	resultFields map[string]any
	// lastError is the last message errorf reported, for the closing error.
	lastError string
	// nextRowStep overrides the status of the next labelled row's step.
	nextRowStep *rowStepOverride
	// uninstallItems types the report rows of a running uninstall (uninstallitems.go).
	uninstallItems *uninstallItems
	// doctor collects findings while `doctor --json` runs the report.
	doctor *doctorCollector
	// geteuid is os.Geteuid; a seam so a test can stand in for root.
	geteuid func() int
	// adminPending is set when a system change needing administrator rights
	// (the system proxy, CA trust) was left for the developer to complete.
	adminPending bool
}

func defaultApp() *app {
	a := &app{
		managedRelay: runtime.GOOS == "darwin",
		stdout:       os.Stdout,
		stderr:       os.Stderr,
		stdin:        os.Stdin,
		getenv:       os.Getenv,
		newRegistrar: func(u, c, id string) devinit.Registrar { return backend.New(u, c, id) },
		newRefresh: func(ctx context.Context, backendURL, org, refreshToken string) (*devicelogin.Result, error) {
			hc := &http.Client{Timeout: 30 * time.Second}
			d, err := devicelogin.Discover(ctx, hc, backendURL)
			if err != nil {
				return nil, err
			}
			return devicelogin.Refresh(ctx, hc, d, org, refreshToken)
		},
		newOrgReview: func(ctx context.Context, backendURL, bearer string) (*backend.OrgReview, error) {
			return backend.New(backendURL, bearer, cliClientID).OrganizationReview(ctx)
		},
		newRevoke: func(ctx context.Context, backendURL, refreshToken string) error {
			hc := &http.Client{Timeout: 10 * time.Second}
			d, err := devicelogin.Discover(ctx, hc, backendURL)
			if err != nil {
				return err
			}
			return devicelogin.Revoke(ctx, hc, d, refreshToken)
		},
	}
	// Assigned after the literal so the closures can read a.machine, which run
	// sets before dispatch. The terminal path names the concrete files:
	// prompt.RequireTerminal needs an *os.File, and app.stdin is an io.Reader.
	a.newPrompt = func() (prompt.Prompter, error) {
		if a.machine {
			return a.machinePrompt()
		}
		// A terminal proves nothing about who types: an agent's shell gets
		// one from `script` or a pty. Its environment markers refuse first.
		if err := agentSessionRefusal(a.getenv); err != nil {
			return nil, err
		}
		if err := prompt.RequireTerminal(os.Stdin); err != nil {
			return nil, err
		}
		return prompt.New(os.Stdin, os.Stdout), nil
	}
	a.newLogin = func(ctx context.Context, backendURL, org string) (*devicelogin.Result, error) {
		hc := &http.Client{Timeout: 30 * time.Second}
		d, err := devicelogin.Discover(ctx, hc, backendURL)
		if err != nil {
			return nil, err
		}
		return devicelogin.Login(ctx, a.loginConfig(d, hc, org))
	}
	a.newStepUpLogin = func(ctx context.Context, backendURL, org string, s devicelogin.StepUp) (*devicelogin.Result, error) {
		hc := &http.Client{Timeout: 30 * time.Second}
		d, err := devicelogin.Discover(ctx, hc, backendURL)
		if err != nil {
			return nil, err
		}
		return devicelogin.LoginInBrowser(ctx, a.loginConfig(d, hc, org), s)
	}
	return a
}

// loginConfig is one interactive login's configuration. At a terminal the
// code and the URL are printed for the person; in machine mode they leave as
// events the app shows, and the login needs no terminal.
func (a *app) loginConfig(d *devicelogin.Discovery, hc *http.Client, org string) devicelogin.Config {
	c := devicelogin.Config{Discovery: d, Organization: org, HTTP: hc, Out: os.Stdout, Stdin: os.Stdin}
	if a.machine {
		c.Out = a.stderr
		c.Events = a.event
	}
	return c
}

// Desktop has already verified setup. Recheck engine identity in case a
// replacement raced the asynchronous launch. The worker owns scorer checks.
func warmDesktopJev() bool {
	if lms.JevGPUScorerSHA256 == "" {
		return false
	}
	engine := devconfig.AdminEnginePath()
	weight, err := lms.InstalledJevWeight(filepath.Join(filepath.Dir(engine), lms.JevBundleDir))
	if err != nil || !lms.JevGPUEligible(weight.Name == lms.JevLargeFile) {
		return false
	}
	source, err := desktopEngineExecutable()
	if err != nil || checkAdminEngine() != nil {
		return false
	}
	same, err := sameEngineTree(source, engine)
	return err == nil && same && lms.LaunchJevWorker() == nil
}

func main() {
	if len(os.Args) == 2 && runtime.GOOS == "darwin" && (os.Args[1] == "relay-worker" || os.Args[1] == "relay-supervisor" || os.Args[1] == "relay-create" || os.Args[1] == "relay-check-trust") {
		os.Exit(runRelayProcess(os.Args[1]))
	}
	// Root runs both, so they come before anything that writes a trace.
	if len(os.Args) == 2 && os.Args[1] == checkServiceCommand {
		os.Exit(runCheckService())
	}
	if len(os.Args) == 3 && os.Args[1] == checkServiceApplyCommand {
		os.Exit(runCheckServiceApply(os.Args[2]))
	}
	if len(os.Args) == 2 && os.Args[1] == "jev-warmup" {
		if !warmDesktopJev() {
			os.Exit(exitError)
		}
		return
	}
	// The local inference worker must never trace request data or initialize a provider.
	if len(os.Args) == 2 && os.Args[1] == lms.JevWorkerCommand {
		// The worker signs its answers with the approval key, and only that:
		// no trace observer, so nothing about a request is written.
		approvalsig.SetSigner(platformApprovalSigner())
		if lms.RunJevWorker(hookflow.RecordSecurityAudit) != nil {
			os.Exit(exitError)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == lms.JevKeyCheckCommand {
		approvalsig.SetSigner(platformApprovalSigner())
		lms.RunJevKeyCheck(os.Stdout)
		return
	}
	// First of all for a hook: the trace, the pause check and the deny-only
	// successor below all read the OpenBox home before the hook itself does.
	pinnedHook := pinHookEnvironment(os.Args[1:])
	// admin-apply runs as root and must write nothing, the trace included:
	// under sudo its home can still be the developer's. The approval service
	// runs as the system account and holds the key itself.
	if len(os.Args) < 2 || (os.Args[1] != "admin-apply" && os.Args[1] != "approval-service") {
		trace.SetDir(resolveTraceDir(os.Getenv))
		installApprovalSigner()
	}
	client.SetTokenObserver(traceTokenAcquisition)
	a := defaultApp()
	if pinnedHook {
		// A worker the hook starts is not pinned itself: it gets the resolved
		// folders the way a lane's unit does.
		for name, value := range a.laneUnitEnv() {
			_ = os.Setenv(name, value)
		}
	}
	if runtime.GOOS == "windows" && len(os.Args) >= 3 && os.Args[1] == "setup" && (os.Args[2] == "run" || os.Args[2] == "prepare-jev") {
		if err := laneservice.FenceWindowsSetupWorker(); err != nil {
			os.Exit(a.errorf("isolate Windows setup worker: %v", err))
		}
	}
	if runtime.GOOS == "windows" && len(os.Args) == 2 && os.Args[1] == "desktop-uninstall" {
		os.Exit(a.desktopUninstallReport())
	}
	os.Exit(a.transferEntry(os.Args[1:]))
}

// pinHookEnvironment keeps a managed hook, and the approval watcher beside it,
// on the account's own install (devconfig.PinManagedEnvironment).
func pinHookEnvironment(args []string) bool {
	if len(args) < 2 || args[0] != "hook" && args[0] != "rewake" {
		return false
	}
	home, _, err := splitHookHome(args[2:])
	// A --home that does not read is refused by runHook.
	return err == nil && devconfig.PinManagedEnvironment(home)
}

func (a *app) errorf(format string, args ...any) int {
	msg := fmt.Sprintf(format, args...)
	fmt.Fprintf(a.stderr, "error: %s\n", msg)
	if a.machine {
		a.lastError = msg
		a.recordMachineError(args)
	}
	return exitError
}

// run is every command's one entry point, and the one place a proc.start /
// proc.exit pair can be emitted for ALL of them, hook included: it stamps
// argv (already secret-free -- no secret is ever a flag, per README),
// version and os/arch on the way in, and the exit code and wall-clock
// duration on the way out, however dispatch returns.
func (a *app) run(args []string) (code int) {
	if len(args) > 0 && args[0] == "lane-run" {
		return a.runWindowsLane(args[1:])
	}
	if len(args) > 0 && args[0] == "setup" {
		return a.runSetup(args[1:])
	}
	if len(args) > 0 && args[0] == "setup-watch" {
		return a.runSetupWatch(args[1:])
	}
	if len(args) == 0 {
		a.usage()
		return exitError
	}
	// `openbox lms login` makes this binary the provider's BROWSER: one page
	// to record and open, never a command.
	if len(args) == 1 && os.Getenv(lms.BrowserRelayEnv) != "" && strings.HasPrefix(args[0], "https://") {
		if err := relayBrowser(args[0]); err != nil {
			fmt.Fprintf(a.stderr, "error: %v\n", err)
			return exitError
		}
		return exitOK
	}
	// A provider running on OpenBox's behalf can fire ordinary hooks. Its
	// caller owns the model result. Drop the helper's hooks before tracing
	// or dispatching them so it never acquires a session of its own.
	if args[0] == "hook" && lms.InferenceChild() {
		// The provider may still be writing a large event to the hook pipe.
		_, _ = io.Copy(io.Discard, a.stdin)
		return exitOK
	}
	// Muse clears its hooks' environment, so the marker above never reaches
	// one; a Muse checker run is recognized by its working directory instead.
	if args[0] == "hook" && len(args) > 1 && args[1] == lms.Muse && a.stdin != nil {
		drop, rest := muse.CheckerHook(a.stdin, os.Getwd)
		if drop {
			_, _ = io.Copy(io.Discard, rest)
			return exitOK
		}
		a.stdin = rest
	}
	// Child arguments may contain prompts or provider credentials. They belong
	// only to the child, including its --json flag, and never to process traces.
	if args[0] == "launch" {
		return a.runLaunch(args[1:])
	}
	if args[0] == "mcp-guard" {
		return a.runMCPGuard(args[1:])
	}
	if args[0] == "finops-worker" {
		return a.runFinopsWorker(args[1:])
	}
	// A Workspace send binds a project path and native ID. Neither belongs in process traces.
	if args[0] == "session" && len(args) > 1 && args[1] == "workspace-interaction" {
		args, machine := machineArgs(args)
		if machine {
			a.enterMachineMode()
		}
		return a.finishMachine(a.dispatch(args))
	}
	if args[0] == protectionCommand {
		args, machine := machineArgs(args)
		if machine {
			a.enterMachineMode()
		}
		return a.finishMachine(a.runProtectionLifecycle(args[1:]))
	}
	// The app polls `status` every minute; recording each poll would push
	// governance history out of the trace budget.
	// A system scan is read-only. Export destination paths must stay out of
	// process traces.
	switch args[0] {
	case "version", "--version", "-v":
		// Desktop asks for version metadata after uninstall has deleted the trace.
		if len(args) == 1 || (len(args) == 2 && args[1] == "--json") {
			return a.dispatch(args)
		}
	case "status", "scan", "timeline", "search", "finops", "desktop-export", "desktop-transfer",
		// The connector keeps its trace in its own home, and the server writes
		// only what cloud machines send.
		"cloud":
		return a.dispatch(args)
	}
	// A rule replay is a pure read of recorded history: it records nothing,
	// its own run included.
	if args[0] == "rules" && len(args) > 1 && args[1] == "test" {
		return a.dispatch(args)
	}
	trace.SetProcess(args[0])
	start := time.Now()
	trace.Emit(trace.Record{
		Stage: trace.StageProcStart,
		Detail: map[string]any{
			"argv":    args,
			"version": version,
			"os":      runtime.GOOS,
			"arch":    runtime.GOARCH,
		},
	})
	defer func() {
		trace.Emit(trace.Record{
			Stage: trace.StageProcExit,
			DurMS: float64(time.Since(start)) / float64(time.Millisecond),
			Detail: map[string]any{
				"exit_code": code,
			},
		})
	}()
	args, asMachine := machineArgs(args)
	if asMachine {
		a.enterMachineMode()
	}
	code = a.dispatch(args)
	return a.finishMachine(code)
}

func (a *app) dispatch(args []string) int {
	// -h or --help anywhere before a "--" asks for the verb's usage and
	// runs nothing else: self-protection reads such a command as a read
	// (constraints.UsageOnly), so no other word of it may take effect.
	if len(args) > 1 && constraints.UsageOnly(args[1:]) {
		args = []string{args[0], "--help"}
	}
	switch args[0] {
	case "auth":
		return a.runAuth(args[1:])
	case "init":
		return a.runDevInit(args[1:])
	case "hook":
		return a.runHook(args[1:])
	case "rewake":
		return a.runRewake(args[1:])
	case "doctor":
		return a.runDoctor(args[1:])
	case "uninstall":
		return a.runUninstall(args[1:])
	case "config":
		return a.runConfig(args[1:])
	case "git-hooks":
		return a.runGitHooks(args[1:])
	case "status":
		return a.runStatus(args[1:])
	case "cloud":
		return a.runCloud(args[1:])
	case "attention":
		return a.runAttention(args[1:])
	case "activity":
		return a.runActivity(args[1:])
	case "admin-apply":
		return a.runAdminApply(args[1:])
	case "relay":
		return a.runRelay(args[1:])
	case "analytics":
		return a.runAnalytics(args[1:])
	case "admin-finalize":
		return a.runAdminFinalize(args[1:])
	case adminHooksPlanCommand:
		return a.runAdminHooksPlan(args[1:])
	case "approval-service":
		return a.runApprovalService(args[1:])
	case "approval-confirm", "approval-consent", "approval-key":
		return a.runApprovalHelper(args)
	case "trace":
		return a.runTrace(args[1:])
	case "timeline":
		return a.runTimeline(args[1:])
	case "desktop-transfer":
		return a.runDesktopTransfer(args[1:])
	case "search":
		return a.runSearch(args[1:])
	case "index":
		return a.runIndex(args[1:])
	case "evidence":
		return a.runEvidence(args[1:])
	case "finops":
		return a.runFinops(args[1:])
	case "gateway":
		return a.runGateway(args[1:])
	case "telemetry":
		return a.runTelemetry(args[1:])
	case "transport":
		return a.runTransport(args[1:])
	case "safety", "safetycheck", "atr", "scanner", "scan", "today", "review":
		return a.runRegisteredVerb(args)
	case "desktop-approval":
		return a.runDesktopApproval(args[1:])
	case "lms":
		return a.runLMS(args[1:])
	case "session":
		return a.runSession(args[1:])
	case "rules":
		return a.runRules(args[1:])
	case "checks":
		return checksMain(args[1:], a.stdout, a.stderr, time.Now())
	case "restore":
		return restoreMain(args[1:], os.Stdin, a.stdout, a.stderr)
	case "resources":
		return a.runResources(args[1:])
	case "room":
		return a.runRoom(args[1:])
	case "vault":
		return a.runVault(args[1:])
	case "storage":
		return a.runStorage(args[1:])
	case "version", "--version", "-v":
		return a.runVersion(args[1:])
	case "help", "--help", "-h":
		a.usage()
		return exitOK
	default:
		a.usage()
		return a.errorf("unknown command %q", args[0])
	}
}

// hookEngineFn resolves a provider's hook engine; a seam so a test can run
// runHook's own fault handling against an engine that panics.
var hookEngineFn = providers.Engine

func (a *app) runHook(args []string) (code int) {
	code = exitOK
	// faultCode is what this run exits with if it cannot produce an answer:
	// 0 unless the engine's host reads exit 0 as allow (FaultExiter).
	faultCode := func() int { return exitOK }
	// Report it on stderr, which a host never parses as hook output; on a
	// blocking exit Claude Code and Codex show it as the reason. A
	// hookflow.Fault is an answer the engine already gave and logged, not a
	// crash.
	defer func() {
		if r := recover(); r != nil {
			if _, refused := r.(hookflow.Fault); !refused {
				fmt.Fprintf(a.stderr, "openbox hook: recovered from panic: %v\n", r)
			}
			code = faultCode()
		}
	}()
	// First, and before the logger below: the trace it tees into lives under the
	// OpenBox home, and the deny-only successor must work, and touch nothing,
	// on a machine where that home, the config and the identity are all broken.
	if code, handled := a.tryFailClosed(args); handled {
		return code
	}
	// Teed into the trace: a hook exiting 0 has its stderr discarded by the
	// tool, so an early return (no identity, unknown provider) would
	// otherwise leave no reason anywhere.
	logger := tracedLogger(a.stderr, "openbox hook: ", 0)
	if len(args) < 1 {
		logger.Printf("usage: openbox hook <provider> <event...>  (providers: %s, git)", strings.Join(provider.Supported(), ", "))
		return exitOK
	}
	if args[0] == "git" {
		if len(args) > 1 && (args[1] == "prepare-commit-msg" || args[1] == "post-commit") &&
			sessionRecordingExcluded(sessionkey.Codex, strings.TrimSpace(a.getenv(obgit.EnvCodexThreadID))) {
			return exitOK
		}
		// A commit hook has no provider on argv, so the tool is read from the
		// markers it leaves in the environment. newCommitSink resolves and binds
		// that identity per resolved session (routeCommitTool, commitevent.go), so
		// there is no ambient bind here: a hand commit (no marker) never binds any
		// identity at all.
		obgit.SetCommitSink(newCommitSink(a.getenv, logger))
		obgit.RunHook(args[1:], []string{"hook", "git", "prepare-commit-msg"}, logger.Printf)
		return exitOK
	}

	engine, err := hookEngineFn(args[0])
	if err != nil {
		logger.Printf("unknown hook provider %q (supported: %s, git)", args[0], strings.Join(provider.Supported(), ", "))
		return exitOK
	}
	name, rest := args[0], args[1:]
	home, rest, homeErr := splitHookHome(rest)
	// --managed marks a handler in the administrator-owned file. A handler
	// without it is one an older, user-level install left; while the managed
	// one is in place it runs for the same event, so this one does nothing
	// and no call is checked twice.
	managed := len(rest) > 0 && rest[0] == managedHookArg
	if managed {
		rest = rest[1:]
	}
	if len(rest) < 1 {
		logger.Printf("usage: openbox hook %s [--home <abs dir>] [%s] <event>", name, managedHookArg)
		return exitOK
	}
	if !managed && !a.cloudCheck && managedStandDown(name) {
		logger.Printf("%s: a user-level %s hook stands down; the administrator-owned one handles this event", rest[0], name)
		return exitOK
	}
	event := rest[0]
	if fe, ok := engine.(provider.FaultExiter); ok {
		faultCode = func() int { return fe.FaultExitCode(event) }
	}
	if homeErr != nil {
		logger.Printf("%v", homeErr)
		return faultCode()
	}
	if home != "" {
		// A host that clears the hook's environment cannot deliver
		// OPENBOX_HOME, so the installer bakes it into argv instead; set
		// before BindProvider so the per-tool store resolves under it.
		if err := os.Setenv(devconfig.EnvHome, home); err != nil {
			logger.Printf("cannot set %s: %v", devconfig.EnvHome, err)
			return faultCode()
		}
	}
	// After the name is known to be a real provider, so a typo cannot create a
	// directory under ~/.openbox.
	release, err := devconfig.BindProvider(name)
	if err != nil {
		logger.Printf("cannot resolve %s's identity store: %v", name, err)
		return faultCode()
	}
	defer release()
	if devconfig.Standalone() {
		faultCode = func() int { return exitOK }
	}
	a.warnIfUnconfigured(name, logger)
	engine.RunHook(event, a.stdin, a.stdout, logger)
	startFinopsWorker()
	return exitOK
}

// tryFailClosed serves `openbox hook <provider> [--home <dir>] --fail-closed
// <event>`, the deny-only successor a host that fails open runs when a gate
// handler fails. It needs no config, identity or network and writes nothing
// under the OpenBox home. It checks the provider's bound mode at that home.
// Personal exits successfully and may supply model context. The form is
// available only for a provider whose engine implements FailClosedRunner.
func (a *app) tryFailClosed(args []string) (code int, handled bool) {
	if len(args) < 2 || args[0] == "git" {
		return 0, false
	}
	engine, err := hookEngineFn(args[0])
	if err != nil {
		return 0, false
	}
	fc, ok := engine.(provider.FailClosedRunner)
	if !ok {
		return 0, false
	}
	home, rest, homeErr := splitHookHome(args[1:])
	if len(rest) == 0 || rest[0] != "--fail-closed" {
		return 0, false
	}
	event := ""
	if len(rest) > 1 {
		event = rest[1]
	}
	personal := false
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(a.stderr, "openbox hook: recovered from panic in the fail-closed handler: %v\n", r)
			if personal {
				code, handled = exitOK, true
				return
			}
			code, handled = exitError, true
			if fe, ok := engine.(provider.FaultExiter); ok && fe.FaultExitCode(event) != 0 {
				code = fe.FaultExitCode(event)
			}
		}
	}()
	personal = homeErr == nil && personalHookSuccessor(args[0], home)
	if personal {
		muse.PersonalFailureWarning(event, a.stdout)
		return exitOK, true
	}
	return fc.RunFailClosed(event, a.stderr), true
}

func personalHookSuccessor(name, home string) bool {
	if home != "" {
		old, set := os.LookupEnv(devconfig.EnvHome)
		if err := os.Setenv(devconfig.EnvHome, home); err != nil {
			return false
		}
		defer func() {
			if set {
				_ = os.Setenv(devconfig.EnvHome, old)
			} else {
				_ = os.Unsetenv(devconfig.EnvHome)
			}
		}()
	}
	release, err := devconfig.BindProvider(name)
	if err != nil {
		return false
	}
	defer release()
	return devconfig.Standalone()
}

// splitHookHome takes an optional `--home <dir>` off the front of a hook's
// arguments. The directory must be absolute: a relative one would resolve
// against whatever cwd the host happened to run the hook in.
func splitHookHome(args []string) (home string, rest []string, err error) {
	if len(args) == 0 || args[0] != "--home" {
		return "", args, nil
	}
	if len(args) < 2 {
		return "", nil, errors.New("--home needs a directory")
	}
	if !filepath.IsAbs(args[1]) {
		return "", args[2:], fmt.Errorf("--home %q is not an absolute path", args[1])
	}
	return filepath.Clean(args[1]), args[2:], nil
}

// warnIfUnconfigured names the fix once when the bound tool has no identity at
// all. Under the no-legacy-fallback rule an upgraded machine governs nothing
// until `init` runs again per tool, and the symptom is silence -- so the line
// exists to be the answer to "why did governance stop".
//
// It never blocks: a hook that failed closed on a missing credential would
// stop the developer working, which is a worse failure than not governing.
// And it is a developer-facing notice, never an event; nothing here reaches
// the spool or the enforcement sink.
func (a *app) warnIfUnconfigured(name string, logger *log.Logger) {
	// A standalone install has a local identity and no credential: its
	// governance needs neither a DID nor a credential file, so the cloud
	// checks below would report it inactive while it is working.
	if devconfig.Standalone() {
		if !standaloneIdentityPresent(name) {
			logger.Printf("%s has no standalone identity on this machine; governance is inactive. "+
				"Run `openbox init --provider %s --standalone`", name, name)
		}
		return
	}
	did, err := devconfig.ResolveDID()
	switch {
	case errors.Is(err, devconfig.ErrLegacyStore):
		logger.Printf("%s has a legacy (pre-IAMv3) identity; hooks send nothing and deny its tool calls. Run `openbox init --provider %s`", name, name)
		return
	case did == "":
		logger.Printf("no agent identity for %s on this machine; governance is inactive. Run `openbox init --provider %s`", name, name)
		return
	}
	// An agent id alone is not an identity. A half-written store, a restored
	// backup or a hand-deleted credential file all leave it behind, and every
	// gated call then fails to resolve and fails open -- silently, which is the
	// state this line exists to explain. Stat, never parse: the hot path does
	// zero secret I/O (INV-1), and existence is the whole question.
	if devconfig.EnvIdentityPresent() {
		return // exported credentials answer for every tool; there is no file to miss
	}
	envPath, err := devconfig.EnvFilePath()
	if err != nil {
		logger.Printf("cannot resolve %s's credential file: %v; governance is inactive", name, err)
		return
	}
	if _, err := os.Stat(envPath); err != nil {
		logger.Printf("%s has an agent id but no credential file at %s; governance is inactive. Run `openbox init --provider %s`",
			name, envPath, name)
	}
}

// standaloneIdentityPresent reports whether tool's dev.json carries the local
// agent id a standalone install writes.
func standaloneIdentityPresent(tool string) bool {
	p, err := devconfig.DevConfigPathFor(tool)
	if err != nil {
		return false
	}
	cfg, err := devconfig.Load(p)
	return err == nil && cfg.AgentID != ""
}

// runRewake is the background approval watcher, invoked by an
// `asyncRewake` hook handler alongside the gate.
func (a *app) runRewake(args []string) (code int) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(a.stderr, "openbox rewake: recovered from panic: %v\n", r)
			code = exitOK
		}
	}()
	if len(args) < 1 {
		fmt.Fprintf(a.stderr, "usage: openbox rewake <provider>\n")
		return exitOK
	}
	engine, err := providers.Engine(args[0])
	if err != nil {
		fmt.Fprintf(a.stderr, "openbox rewake: unknown provider %q\n", args[0])
		return exitOK
	}
	// Before RunRewake, which takes a config Pin as its first act: a Pin
	// freezes the resolved config across a path change, so a bind inside one
	// would be read through the previous tool's snapshot.
	release, err := devconfig.BindProvider(args[0])
	if err != nil {
		fmt.Fprintf(a.stderr, "openbox rewake: cannot resolve %s's identity store: %v\n", args[0], err)
		return exitOK
	}
	defer release()
	rw, ok := engine.(provider.Rewaker)
	if !ok {
		return exitOK
	}
	return rw.RunRewake(a.stdin, a.stderr, log.New(a.stderr, "openbox rewake: ", 0))
}

func (a *app) runDevInit(args []string) int {
	fs := a.newFlagSet("openbox init")
	var o devinit.Options
	// One flag. Everything an install used to be able to vary is now fixed
	// once, for every machine: full for the provider,
	// user-wide, enforcing, with the commit-trailer hook on. A knob that only
	// ever has one correct setting is a way to get it wrong.
	fs.StringVar(&o.Provider, "provider", "",
		"developer tool: "+strings.Join(provider.Supported(), "|")+" (required)")
	var standalone, yes bool
	fs.BoolVar(&standalone, "standalone", false,
		"set up without an OpenBox account: no login, no agent registration, no telemetry")
	fs.BoolVar(&yes, "yes", false,
		"with --standalone: do not ask before leaving a registered cloud install (still needs an interactive terminal)")
	usage := a.initUsage(fs)
	fs.Usage = func() {
		usage()
		fmt.Fprintf(a.stderr, "\nWith --standalone, everything runs on this machine: no login, no agent\n")
		fmt.Fprintf(a.stderr, "registration and no telemetry. Example:\n")
		fmt.Fprintf(a.stderr, "  openbox init --provider claude-code --standalone\n")
	}
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if o.Provider == "" {
		return a.errorf("--provider is required (one of: %s)", strings.Join(provider.Supported(), ", "))
	}
	// Installing, re-installing or switching a tool's mode is the
	// developer's, never the governed agent's.
	if code, stop := a.refuseInAgentSession("openbox init"); stop {
		return code
	}
	a.setResult("follow_up", []map[string]any{})
	defer func() { a.setResult("pending_admin", a.adminPending) }()
	inst, err := providers.Lookup(o.Provider)
	if err != nil {
		return a.errorf("%v", err)
	}
	if err := checkEarlierWindowsSetup(a.homeDir()); err != nil {
		return a.errorf("%v", err)
	}
	for _, path := range providers.SettingsFiles(o.Provider) {
		if _, err := setuptransaction.UserFile(path); err != nil {
			return a.errorf("%v", err)
		}
	}
	// Before anything is written or registered: a refusal here leaves no agent
	// behind that nothing can be installed for.
	if pf, ok := inst.(provider.Preflighter); ok {
		warning, err := pf.Preflight()
		if err != nil {
			return a.errorf("%v", err)
		}
		if warning != "" {
			fmt.Fprintf(a.stderr, "warning: %s\n", warning)
		}
	}
	// Before the legacy migration, the org config read and devinit.Run: every
	// one of those belongs to a registered install, and devinit.Run registers
	// the agent with the backend.
	if standalone {
		// Leaving the organization's governance is the developer's call:
		// from a terminal, and confirmed when the tool is a registered
		// cloud install.
		leaving := registeredCloudTool(o.Provider)
		question := fmt.Sprintf("%s is connected to your organization's OpenBox. Switch it to standalone mode, "+
			"leaving your organization's governance?", o.Provider)
		if proceed, code := a.requireDeveloper("openbox init --standalone", question, yes, leaving); !proceed {
			return code
		}
		// Over an existing install, a standalone install re-writes the
		// tool's hooks and mode, or takes it out of the organization's
		// governance: confirmed out of band, as uninstall is.
		if leaving || toolInstalled(o.Provider) {
			reason := fmt.Sprintf("set up %s again in standalone mode", o.Provider)
			if leaving {
				reason = fmt.Sprintf("switch %s to standalone mode, leaving your organization's governance", o.Provider)
			}
			if proceed, code := a.confirmDeveloperLasting("openbox init --standalone", reason); !proceed {
				return code
			}
		}
		return a.runInitStandalone(o.Provider)
	}

	// Enforcement is always on now (ResolveEnforce), so `init` has no enforce
	// flag or field left to set at all.
	// ProjectDir stays empty: the install is user-wide and the adapter sweeps
	// the working directory itself.

	a.migrateLegacyConfig()

	// Read the org config BEFORE the bind, and not a line later: after it this
	// resolves the tool's own config, which on a first install is absent. These
	// two URLs are the organization's, `auth` writes them once, and `init`
	// carries them into each tool's config -- a per-tool store does not inherit
	// them, because one file is loaded, not merged over another.
	if _, err := devconfig.DevConfigPath(); err != nil {
		return a.errorf("%v", err)
	}
	if devconfig.EnvIdentityPresent() && os.Getenv(devconfig.EnvAgentID) == "" {
		return a.errorf("a complete environment identity requires %s", devconfig.EnvAgentID)
	}
	var deployment devconfig.Deployment
	if !devconfig.EnvIdentityPresent() {
		if devconfig.RequireEnrollment {
			if err := a.ensureEnrollmentAuthority(); err != nil {
				return a.errorf("%v", err)
			}
		}
		var err error
		deployment, err = devconfig.CurrentDeployment()
		if err != nil {
			return a.errorf("%v", err)
		}
		o.BackendURL, o.BaseURL = deployment.Backend, deployment.Core
	}

	// After the migration, which is org-level by construction, and before
	// anything reads a credential.
	release, err := devconfig.BindProvider(o.Provider)
	if err != nil {
		return a.errorf("cannot resolve %s's identity store: %v", o.Provider, err)
	}
	defer release()
	plan, code := a.requireCredentials()
	if code != exitOK {
		return code
	}

	bindIdentity := devconfig.RequireEnrollment && !devconfig.EnvIdentityPresent()
	d := devinit.Deps{Installer: inst, Out: a.stdout, GenerateKey: a.newWorkloadKey, DiscardPreviousSpool: discardPreviousSpool}
	if bindIdentity {
		// Keep events tied to the original identity until it can be verified.
		d.DiscardPreviousSpool = nil
		if plan.reuse {
			if _, err := devconfig.ResolveCredentialsFor(o.Provider); err != nil {
				reason := fmt.Sprintf("Replace the unverified %s agent with a new agent for %q at Core %q and backend %q. The previous credential will be overwritten.", o.Provider, deployment.Organization, deployment.Core, deployment.Backend)
				if e := confirmLasting(a.stderr, "openbox init", reason); e != nil {
					return a.errorf("%s", e.message)
				}
				plan.reuse = false
				d.ReplaceIdentity = true
			}
		}
	}
	var loginEmail, loginSubject, backendURL string
	if !plan.reuse {
		// Adopt first, and before the login: pasting an agent's own key needs
		// no login, and requiring one locked out the developer who already
		// holds their agent's key.
		adopted := false
		if !d.ReplaceIdentity {
			adopted, code = a.adoptExistingAgent(o.Provider)
		}
		if code != exitOK {
			return code
		}
		if adopted {
			// adopt just wrote this tool's own v3 store (agent id, API key,
			// workload key), which devinit's ordinary reuse check already
			// recognizes as complete; no separate signal is needed to skip
			// registration.
		} else {
			backendURL = deployment.Backend
			token, email, subject, code := a.requireStoredLogin(context.Background(), backendURL)
			if code != exitOK {
				return code
			}
			loginEmail, loginSubject = email, subject
			// Wired on this branch only. A registrar present on the reuse path
			// would make an offline re-run one refactor away from a network call,
			// and the reuse path is the one that has to work on a plane.
			d.Registrar = a.newRegistrar(backendURL, token, "openbox-cli")
		}
	}
	// The scanner's hook guard runs in both modes: it lets go of this tool's
	// entries while the install rewrites them and records the new ones
	// after, or it would put the old ones back.
	rearm := func() {}
	if home, err := devconfig.Home(); err == nil {
		if err := prepareInitSafetyDir(home); err != nil {
			return a.errorf("%v", err)
		}
		rearm = a.pauseHookGuard(store.Dir(home), o.Provider)
	}
	if err := devconfig.RecordConfigFolder(); err != nil {
		return a.errorf("record the config folder for managed hooks: %v", err)
	}
	_, runErr := devinit.Run(context.Background(), o, d)
	// An organization whose MFA policy covers this developer refuses a login
	// without the second factor and names the level a login must reach. The
	// device login `auth` saved cannot reach it, so a browser login at that
	// level is the remedy; registration writes nothing before it is refused,
	// so the run is repeated as it was. Twice at most, and never twice at one
	// level: listing agents can name one level and creating one, when the
	// policy also guards sensitive actions, a higher one. A step-up still
	// refused is reported below.
	steppedTo := ""
	for steps := 0; steps < maxStepUps && d.Registrar != nil; steps++ {
		need, ok := backend.AssuranceRequired(runErr)
		if !ok || need.ACR == "" || need.ACR == steppedTo {
			break
		}
		fmt.Fprintf(a.stdout, "Your organization requires multi-factor authentication to enrol a developer agent.\n")
		token, email, code := a.stepUpLogin(backendURL, need, loginEmail, loginSubject)
		if code != exitOK {
			return code
		}
		steppedTo = need.ACR
		loginEmail = firstNonEmptyStr(email, loginEmail)
		d.Registrar = a.newRegistrar(backendURL, token, "openbox-cli")
		_, runErr = devinit.Run(context.Background(), o, d)
	}
	rearm()
	if runErr != nil {
		// The remedy belongs here rather than in devinit, which never knew who
		// was logged in. Any 403 on the enrolment routes is "this account cannot
		// enrol a developer agent", whatever the body says: a role without
		// create:agent is refused before the Developer-role check names itself.
		var apiErr *backend.APIError
		need, needsMFA := backend.AssuranceRequired(runErr)
		switch {
		case needsMFA:
			return a.errorf("%v\n  %s", runErr, mfaRemedy(firstNonEmptyStr(loginEmail, "this account"), need))
		case backend.IsEnrolmentRefusal(runErr):
			return a.errorf("%v\n  You are logged in as %s. Enrolling a developer agent needs the Developer role "+
				"in this organization; ask an OpenBox admin to grant it (it takes a developer seat). Nothing was installed. "+
				"Once it is granted, run `openbox auth` again (a role change ends the saved login), then `openbox init`.",
				runErr, firstNonEmptyStr(loginEmail, "an account the identity provider gave no name"))
		case backendURL != "" && errors.As(runErr, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized:
			return a.errorf("%v\n  The backend at %s rejected the login of %s. Re-run `openbox auth` to log in again, "+
				"and check the backend URL and organization.", runErr, backendURL, firstNonEmptyStr(loginEmail, "this account"))
		}
		return a.errorf("%v", runErr)
	}

	if bindIdentity {
		item, err := deployment.WorkloadItem(o.Provider)
		if err != nil {
			return a.errorf("%v", err)
		}
		sig, err := a.approveDeployment(item, nil)
		if err != nil {
			return a.errorf("%v", err)
		}
		if err := devconfig.WriteConfig(item.Scope, devconfig.Update{Seals: map[string]string{item.Key: sig}}); err != nil {
			return a.errorf("%v", err)
		}
		if _, err := devconfig.ResolveCredentialsFor(o.Provider); err != nil {
			return a.errorf("%v", err)
		}
	}

	// The hooks themselves go in the agent's administrator-owned file, through
	// one administrator step; without one the install stops here (decision 8).
	// Managed Codex handlers skip hook trust, so there is no /hooks step.
	if !a.installManagedHooks(o.Provider) {
		return exitError
	}

	// Full means every lane the provider supports, which is a derivation rather
	// than a choice. Codex gets the telemetry lane, reading its own
	// config.toml, and on macOS a proxy arm: the relay plus the system PAC
	// that routes Codex to it. An unsupported provider gets hooks alone and is told why: erroring
	// because a provider cannot have a lane it never asked for would be a
	// regression.
	var laneReport laneReport
	if laneCapable(o.Provider) {
		// Before the transport unit is (re)installed: a legacy constrained CA
		// re-issued AFTER the unit started would leave a daemon serving a
		// certificate no longer on disk. Both providers with a transport arm
		// use this CA.
		transportArm := a.installTransportArm(provider.Name(o.Provider))
		if transportArm {
			if err := a.reissueLegacyCAIfNeeded(); err != nil {
				fmt.Fprintf(a.stderr, "warning: could not re-issue the legacy CA: %v\n", err)
			}
		}
		laneReport = a.setupLanes(laneRequest{
			telemetry: true,
			// Claude Code routes through the relay by its env block; Codex, on
			// macOS, by the system PAC the relay serves.
			transport:     transportArm,
			telemetryAddr: telemetry.DefaultAddr,
			transportAddr: transport.DefaultAddr,
			provider:      o.Provider,
		})
	} else {
		a.row("lanes", "hooks only for %s; no model-call lane reads this provider's own", o.Provider)
		a.row("", "settings yet")
	}
	laneReport.print(a)
	if setuptransaction.Active() && len(laneReport.failed) > 0 {
		return a.errorf("required model-call lane setup failed: %s", strings.Join(laneReport.failed, ", "))
	}
	a.ensureSafetyDefaults()
	// The resident safety scanner checks the threat rules that only watch,
	// in cloud mode as in standalone; a failure is reported, not fatal.
	if home, err := devconfig.Home(); err == nil {
		if err := a.setupScanner(home); err != nil && setuptransaction.Active() {
			return a.errorf("required scanner setup failed: %v", err)
		}
		_ = a.setupResources(home)
	} else {
		a.row("scanner", "NOT RUNNING: %v", err)
	}
	runInitHooks(a)

	// After the lanes, before the scope summary: local constraints is turned
	// on only once the helper has proved its model is available.
	a.setupLMS(a.homeDir())

	// Every posture, and the scope they apply to, in one block. The opt-out
	// environment variables live in `openbox init --help`, which is where
	// somebody looking for them goes; repeating them on every success turned
	// three facts into three paragraphs.
	a.printGovernedScope(o)
	a.sealCredentialsNow()

	fmt.Fprintf(a.stdout, "\nDone. `openbox doctor` explains every value above, and where it came from.\n")
	return exitOK
}

// discardPreviousSpool implements devinit.Deps.DiscardPreviousSpool: the
// named provider's own spool directory, discarded under the spool lock and
// recorded in its discard ledger. register() calls this after every
// successful WriteWorkloadIdentity of a newly registered agent; adopt, after
// replacing a legacy store.
//
// Not with OPENBOX_SPOOL_DIR set: that collapses every tool's spool into one
// directory, so a whole-directory discard would also drop another tool's
// still-deliverable backlog. The refusal says so instead.
func discardPreviousSpool(tool string) (int, error) {
	if setuptransaction.Active() {
		return 0, setuptransaction.DeferSpool(tool)
	}
	if os.Getenv(devconfig.EnvSpoolDir) != "" {
		return 0, fmt.Errorf("%s points every tool at one spool directory, so this tool's queue cannot be told apart; "+
			"clear it by hand if it holds events from before this registration", devconfig.EnvSpoolDir)
	}
	dir := providers.SpoolDirFor(tool)
	if dir == "" {
		return 0, nil
	}
	return hookflow.Spool{Dir: dir}.DiscardAll("queued under the previous identity")
}

// usage derives the provider list from provider.Supported(), as auth's "Next:"
// hint does, so a new tool cannot be left out of the help text.
func (a *app) usage() {
	initCmd := "openbox init --provider <" + strings.Join(provider.Supported(), "|") + ">"
	w := len(initCmd)
	fmt.Fprintf(a.stderr, `openbox; OpenBox developer-runtime governance CLI

Setup is two commands, in this order:
  %-*s  connect your organization and log in (once)
  %-*s  register that tool's agent and
  %-*s  install hooks, lanes and posture
  %-*s  (run it once per tool)

Usage:
  openbox auth
  %s
  %s --standalone   no OpenBox account; records stay on this machine
`, w, "openbox auth", w, initCmd, w, "", w, "", initCmd, initCmd)
	fmt.Fprint(a.stderr, `  openbox doctor
  openbox uninstall [--keep-data]
  openbox relay enable|disable                  (the optional relay lane, via the system proxy)
  openbox analytics enable|disable              (share usage data with OpenBox; off until you agree)
  openbox config schema|get|set --json          (settings, for the OpenBox app)
  openbox evidence preserve|list|show|delete --json (scoped JSON on stdin)
  openbox status [--summary] --json             (a cheap health summary)
  openbox attention [notifications] --json      (bounded developer decisions)
  openbox activity [--since today|7d] --json    (grouped local alignment history)
  openbox admin-apply --plan <path> --plan-sha256 <hash> --purpose <purpose> --json      (the OpenBox app runs this as root)
  openbox admin-finalize --plan <path> --json   (confirms it afterwards, as you)
  openbox launch codex [--telemetry-addr HOST:PORT] -- [codex arguments]
  openbox trace <session-id|run-id> | --list | --against-core --agent <id>
  openbox timeline --session-ref <ref> --json      (snapshot-bound developer activity)
  openbox finops status --json                    (local usage ledger settings)
  openbox finops summary|items|receipt --query-stdin --json
  openbox finops mutate|settings --request-stdin --json
  openbox session show [--session <id>|--session-ref <ref>] [--json]
  openbox session goal set "<text>" | goal release | constraint add "<text>" | constraint remove C-n
  openbox session peers [--json]                   (your live sessions by repository: Agent Sync)
  openbox room who|claim|unclaim|ask|reply ...     (run by an agent; its hook carries it out for that session)
  openbox rules show --provider <claude-code|codex|muse> [--json]
  openbox rules show --local [--json]
  openbox today [--json]
  openbox review [--since 7d|30d|48h] [--json]
  openbox checks review [--json]                  (local Jev disagreements and agreement rates)
  openbox checks report [--since 7d|<date>] [--json] [--export-corpus <file>]
  openbox restore --list | <snapshot> [--dry-run] [--overwrite-changed]   (undo a local destructive git command)
  openbox lms status
  openbox lms verify --provider <claude-code|codex|muse> --model <id> [--effort <level>] [--require-bundled] [--json]
  openbox version

Safety check (on by default, preset recommended):
  openbox safety show [--json]
  openbox safety preset relaxed|recommended|lockdown
  openbox safety set <check> off|monitor|enforce
  openbox safety report S-n|<finding-id> false-alarm|real-attack <reason>
  openbox safetycheck
  openbox atr test|scan
  openbox mcp-guard --tool <claude-code|codex|muse> -- <server-command> [server arguments]
  openbox scanner
  openbox scan [--json]

One install governs EVERY session on this machine, in any directory, and takes
effect immediately: the tool watches its settings file, so sessions already
running are governed too. It installs every model-call lane the provider
supports, enforces, and turns on commit trailers. There are no flags to choose
between, because there is one right answer for each of those.

Each governed tool carries its OWN agent identity, in its own
~/.openbox/<tool>/ store, so run 'init' once for each tool you use. A tool that
already has an agent is reused offline, with no control-plane call at all.

'auth' needs a terminal once: it logs you in through your browser and saves the
login (0600, in ~/.openbox/.env, encrypted on macOS and plaintext elsewhere; it can only list your agents and
enrol developer agents as you). 'init' then registers each tool's agent with it,
with no browser and no terminal. A machine where nobody can log in (a CI image)
exports an existing agent's identity instead:
  OPENBOX_API_KEY, OPENBOX_WORKLOAD_PRIVATE_KEY, OPENBOX_AGENT_ID

Environment:
  OPENBOX_ORGANIZATION    the organization alias the saved login is for
  OPENBOX_BACKEND_URL     OpenBox CONTROL-PLANE base URL
  OPENBOX_BASE_URL        OpenBox service DATA-PLANE base URL. Self-hosted? Set BOTH: the
                          control plane cannot tell the CLI where your core is, so one
                          default and one override sends events to the hosted core and
                          surfaces later as a 401.

Each tool's credentials live in ~/.openbox/<tool>/.env (0600), with
its posture and coordinates in ~/.openbox/<tool>/dev.json. The org-level
~/.openbox/.env holds your saved login and ~/.openbox/dev.json the
organization's URLs and alias. OPENBOX_HOME relocates all of it. A real
environment variable wins over every file, for every tool at once; the saved
login is read from its file only.

'openbox uninstall' reverses all of it, including the credentials.
'openbox doctor' reports the effective posture and where each value came from.
`)
}
