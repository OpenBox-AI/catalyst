package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// `openbox auth` connects this machine to an organization and logs the person
// in, and nothing else. It still registers no agent and writes no agent
// credential: identity is per tool, so `openbox init --provider <tool>` mints
// that tool's agent, using the login saved here. What is written here is the
// part every tool shares -- two URLs and the organization alias, and the
// person's login -- and only to the org-level files.

type authFields struct {
	backendURL   string
	baseURL      string
	organization string
}

func (a *app) runAuth(args []string) int {
	fs := a.newFlagSet("openbox auth")
	// --login is the one flag: an interactive device sign-in that links the
	// registered developer agents to you and pins the org's bundle signing
	// key. It writes no credential. --repin only qualifies --login.
	login := fs.Bool("login", false, "sign in through your organization's device flow and link your developer agents to you")
	repin := fs.Bool("repin", false, "with --login: replace an already pinned safety-bundle signing key with the one your organization serves now")
	review := fs.Bool("review", false, "read what your organization requires (rules, reviewer, enforced settings) with your login; changes nothing")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *review {
		if *login || *repin || fs.NArg() > 0 {
			return a.errorf("`openbox auth --review` takes nothing else")
		}
		return a.runAuthReview()
	}
	if *login {
		if fs.NArg() > 0 {
			return a.errorf("`openbox auth --login` takes no arguments; got %q", fs.Arg(0))
		}
		return a.runAuthLogin(*repin)
	}
	if *repin {
		return a.errorf("--repin is only meaningful with --login")
	}
	// No other flags. Every one of the thirteen was a way to do this without a
	// terminal, and each was also a way to get it wrong: a secret in argv, a
	// confirmation skipped, a credential file written somewhere the hooks do not
	// read. Provisioning without a terminal is still possible and better served
	// by the environment or the files themselves, which already outrank
	// anything this command writes.
	if fs.NArg() > 0 {
		return a.errorf("`openbox auth` takes no arguments (only --login); it prompts. Got %q.\n%s",
			fs.Arg(0), prompt.NonInteractiveHelp)
	}

	a.migrateLegacyConfig()

	// Explicitly the org file, not EnvFilePath(): this command writes the one
	// credential every tool shares, and nothing it writes may land in a
	// per-tool store.
	envPath, err := devconfig.OrgEnvFilePath()
	if err != nil {
		return a.errorf("%v", err)
	}
	// Read before anything is asked, so an unreadable file is reported before
	// the person spends a browser login on a run that cannot save it.
	if _, err := devconfig.ParseEnvFile(envPath); err != nil {
		return a.errorf("%v", err)
	}
	path, err := devconfig.DevConfigWritePath()
	if err != nil {
		return a.errorf("%v", err)
	}
	cfg, err := devconfig.Load(path)
	if err != nil {
		return a.errorf("%v", err)
	}
	previous, previousErr := devconfig.CurrentDeployment()
	if previousErr != nil {
		previous = devconfig.Deployment{}
	}
	defaults, err := devconfig.EnrollmentEndpoints(cfg)
	if err != nil {
		defaults, err = devconfig.EnrollmentEndpoints(devconfig.DevConfig{})
	}
	if err != nil {
		return a.errorf("%v", err)
	}

	// Prefilled from what is on the machine, so a re-run to fix one URL keeps
	// the organization.
	f := authFields{
		backendURL:   defaults.Backend,
		baseURL:      defaults.Core,
		organization: cfg.Organization,
	}

	p, err := a.newPrompt()
	if err != nil {
		return a.errorf("%v", err)
	}
	if f, err = collectAuthFields(p, f); err != nil {
		return a.errorf("%v", err)
	}

	dest, err := devconfig.EnrollmentEndpoints(devconfig.DevConfig{BaseURL: f.baseURL, BackendURL: f.backendURL})
	if err != nil {
		return a.errorf("%v", err)
	}
	f.baseURL, f.backendURL = dest.Core, dest.Backend
	deployment := devconfig.Deployment{Endpoints: dest, Organization: f.organization}

	// Both URLs are chosen here, so this is where the mismatch is visible. One
	// default and one override sends events to the hosted core and surfaces
	// later as a 401 with nothing naming a URL.
	if selfHostedWithoutDataPlane(f.backendURL, f.baseURL) {
		fmt.Fprintf(a.stderr,
			"warning: the backend is %s but the core URL is the hosted default (%s).\n"+
				"         If OpenBox is self-hosted, set the core URL to your own OpenBox service.\n",
			f.backendURL, devconfig.DefaultBaseURL)
	}

	// Cancelling (Ctrl-C, or the app's Cancel, which sends SIGTERM) stops the run while it waits on
	// the browser, before anything is written. The signals stay caught to the end of the run, so a
	// cancel that arrives once saving has started does not stop it between the coordinates and the
	// login: the save finishes, and the app has been told (saving_login) to stop offering Cancel.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// No login is persisted unless the browser flow succeeds.
	var res *devicelogin.Result
	browserLogin := func() error {
		var loginErr error
		res, loginErr = a.newLogin(ctx, f.backendURL, f.organization)
		if ctx.Err() != nil {
			traceAuthStep("login_failed", "canceled")
			return errAuthCanceled
		}
		if loginErr != nil {
			traceAuthStep("login_failed", "login")
			return fmt.Errorf("login failed: %w\n  No login was written.", loginErr)
		}
		if res == nil || strings.TrimSpace(res.RefreshToken) == "" {
			return fmt.Errorf("the identity provider returned no login to save")
		}
		return nil
	}
	if devconfig.RequireEnrollment {
		if err := a.ensureEnrollmentAuthority(); err != nil {
			return a.errorf("%v", err)
		}
		deployment.Seal = cfg.Seals[devconfig.DeploymentKey]
		deployment.Seal, err = a.approveDeployment(deployment.Item(path), browserLogin)
	} else {
		err = browserLogin()
	}
	if err != nil {
		return a.errorf("%v", err)
	}

	if ctx.Err() != nil {
		return a.errorf("%v", errAuthCanceled)
	}
	// From here the run is not cancelled: see the signal handling above.
	a.event("saving_login", map[string]any{"organization": f.organization})

	// The coordinates first, then the login: a run that cannot write them
	// must not leave a login paired with a stale or missing organization.
	if code := a.writeCoordinates(f, deployment.Seal); code != exitOK {
		return code
	}
	if code := a.saveLogin(envPath, previous, deployment, res); code != exitOK {
		return code
	}
	a.warnShadowedByEnv(envPath)
	a.event("saved_login", map[string]any{
		"organization": f.organization,
		"backend_url":  strings.TrimSpace(f.backendURL),
		"core_url":     strings.TrimSpace(f.baseURL),
	})
	a.printAuthNextSteps(f.organization)
	return exitOK
}

// errAuthCanceled is a sign-in stopped before anything was saved.
var errAuthCanceled = errors.New("sign-in was canceled; nothing was written")

func collectAuthFields(p prompt.Prompter, f authFields) (authFields, error) {
	var err error
	if f.backendURL, err = p.Line(prompt.KeyBackendURL, "Backend URL (control plane)", f.backendURL); err != nil {
		return f, err
	}
	if f.baseURL, err = p.Line(prompt.KeyCoreURL, "Core URL (data plane)", f.baseURL); err != nil {
		return f, err
	}
	alias, err := p.Line(prompt.KeyOrganization, "Organization (the name you type on the dashboard login page)", f.organization)
	if err != nil {
		return f, err
	}
	if f.organization, err = devconfig.NormalizeOrganizationAlias(alias); err != nil {
		return f, err
	}
	return f, nil
}

// saveLogin saves the person's login to the org-level credential file, and
// nothing else, removing the retired organization key in the same write.
//
// Say what that costs, because no comment or document in this repo may imply
// otherwise: outside a macOS release install, which encrypts it
// (credentialseal.go), the file is plaintext, 0600 on macOS and Linux and
// unprotected on Windows, and anything running as the developer -- including the governed
// agent itself -- can read it. What bounds it is the backend, which accepts an
// openbox-cli token only for listing the person's agents and enrolling
// developer agents as them; and revocation, on the next `auth` and on
// `uninstall`. Persisting it buys an `init` that needs no browser; it hardens
// nothing.
//
// A replaced login is revoked only after the new one is safely written, so a
// failed write never leaves the machine with neither, and only against
// previousBackendURL, the deployment it was made for. The read and the write
// hold the login lock, so a concurrent `init` cannot rotate the old token over
// the new one in between.
func (a *app) saveLogin(envPath string, previous, current devconfig.Deployment, res *devicelogin.Result) int {
	lockCtx, cancel := context.WithTimeout(context.Background(), loginLockWait)
	defer cancel()
	release, err := devconfig.LockLogin(lockCtx)
	if err != nil {
		return a.errorf("%v", err)
	}
	defer release()
	existing, err := devconfig.ParseEnvFile(envPath)
	if err != nil {
		return a.errorf("%v", err)
	}
	if res == nil || strings.TrimSpace(res.RefreshToken) == "" {
		traceAuthStep("login_failed", "no_refresh_token")
		return a.errorf("login failed: the identity provider returned no login to save.\n  Nothing was written.")
	}
	if err := current.SaveLogin(envPath, res.RefreshToken, devconfig.EnvControlToken); err != nil {
		traceAuthStep("login_failed", "write_env_file: "+err.Error())
		return a.errorf("save the login: %v", err)
	}
	fmt.Fprintf(a.stdout, "✓ logged in as %s; saved the login to %s (0600; valid only for enrolling developer agents)\n",
		firstNonEmptyStr(res.Email, "you"), envPath)
	if existing[devconfig.EnvControlToken] != "" {
		fmt.Fprintf(a.stdout, "- removed the organization key from %s; it is no longer used\n", envPath)
	}
	traceAuthStep("login_saved", "")
	release()
	a.sealCredentialsNow()

	if old := existing[devconfig.EnvLoginRefreshToken]; old != "" && old != res.RefreshToken && previous.Backend != "" && previous.CheckLogin(existing) == nil {
		a.revokeReplacedLogin(previous.Backend, old, res.RefreshToken)
	}
	return exitOK
}

// revokeReplacedLogin ends the login this run replaced, but only when it is
// provably a different identity-provider session from the new one. A second
// device login approved in the same browser session joins that session, and
// revoking the old token then ends it -- the login just saved included. So
// both must carry a session id and the two must differ; otherwise the old one
// is left to expire, and one line says so. Neither token is ever printed.
func (a *app) revokeReplacedLogin(backendURL, old, fresh string) {
	if setuptransaction.Active() {
		return
	}
	oldSID, newSID := devicelogin.SessionID(old), devicelogin.SessionID(fresh)
	if oldSID == "" || newSID == "" || oldSID == newSID {
		fmt.Fprintf(a.stdout, "- did not revoke the previous login: it may share a session with the new one; it expires on its own\n")
		traceAuthStep("previous_login_kept", "same_or_unknown_session")
		return
	}
	if err := a.newRevoke(context.Background(), backendURL, old); err != nil {
		fmt.Fprintf(a.stderr, "warning: could not revoke the previous login: %v\n", err)
		return
	}
	traceAuthStep("previous_login_revoked", "")
}

// loginLockWait bounds how long a command waits for another one holding the
// stored login (a refresh is one HTTP exchange, so this is generous).
const loginLockWait = 60 * time.Second

// traceAuthStep is auth's ONE local trace point: it never carries a token or
// any other credential, only what happened and why not when it did not -- the
// same "kid/exp/status, never the token" boundary the workload token exchange
// itself holds.
func traceAuthStep(outcome, reason string) {
	detail := map[string]any{}
	if reason != "" {
		detail["reason"] = reason
	}
	trace.Emit(trace.Record{Stage: trace.StageAuth, Outcome: outcome, Detail: detail})
}

// writeCoordinates deliberately not provider.ConfigUpdate: `auth` writes
// coordinates, never an install's identity or posture. And deliberately unbound: these are the
// org's coordinates, which `init` reads once and carries into each tool's own
// config.
func (a *app) writeCoordinates(f authFields, seal ...string) int {
	var seals map[string]string
	if len(seal) > 0 && seal[0] != "" {
		seals = map[string]string{devconfig.DeploymentKey: seal[0]}
	}
	path, err := devconfig.DevConfigWritePath()
	if err != nil {
		return a.errorf("%v", err)
	}
	if err := devconfig.WriteConfig(path, devconfig.Update{
		Seals:        seals,
		BackendURL:   strings.TrimSpace(f.backendURL),
		BaseURL:      strings.TrimSpace(f.baseURL),
		Organization: strings.TrimSpace(f.organization),
	}); err != nil {
		return a.errorf("write dev config: %v", err)
	}
	fmt.Fprintf(a.stdout, "✓ wrote %s  (URLs and organization; no secrets)\n", path)
	return exitOK
}

// Report ignored environment settings without echoing their values.
// The organization key gets its own line, because it is not shadowing
// anything: nothing reads it any more, and a reader who exported it needs to
// know it did not take, not to reconcile it with a file.
//
// Nothing about the agent key, seed, DID or agent id: `auth` does not write
// them, and warning about a file this run did not touch would send somebody
// unsetting a variable that is doing no harm.
func (a *app) warnShadowedByEnv(envPath string) {
	devPath, _ := devconfig.DevConfigWritePath()
	for _, s := range []struct{ name, file string }{
		{devconfig.EnvBaseURL, devPath},
		{devconfig.EnvBackendURL, devPath},
		{devconfig.EnvOrganization, devPath},
	} {
		if a.getenv(s.name) == "" {
			continue
		}
		fmt.Fprintf(a.stderr, "warning: %s is set. Stored enrollment uses the deployment in %s.\n", s.name, s.file)
	}
	if a.getenv(devconfig.EnvControlToken) != "" {
		fmt.Fprintf(a.stderr, "warning: %s is set but no longer used; unset it.\n", devconfig.EnvControlToken)
	}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (a *app) printAuthNextSteps(organization string) {
	fmt.Fprintf(a.stdout, "\nNext: openbox init --provider <%s>\n", strings.Join(provider.Supported(), "|"))
	fmt.Fprintf(a.stdout, "  It uses this login; no browser needed. You need the Developer role in %s.\n", organization)
	fmt.Fprintf(a.stdout, "  That registers an agent for the tool, installs its hooks and every model-call\n")
	fmt.Fprintf(a.stdout, "  lane it supports. One run governs every session on this machine, in any\n")
	fmt.Fprintf(a.stdout, "  directory; there is no scope to choose and nothing to repeat per project.\n")
	fmt.Fprintf(a.stdout, "  Run it once per tool: each carries its own agent identity.\n")
	fmt.Fprintf(a.stdout, "  Your org's identity provider must be initialized by an OpenBox admin before\n")
	fmt.Fprintf(a.stdout, "  `init` can register; it will say so if that has not happened yet.\n")
	// The URLs written above are the organization's, and `init` copies them into
	// each tool's own config -- one file is loaded, never merged over another.
	// So a re-run that corrects a URL has no runtime effect until every already
	// installed tool re-runs init, and a person who is not told that will watch
	// a corrected core URL change nothing.
	fmt.Fprintf(a.stdout, "  Already installed? Re-run it for each tool to pick up a changed URL.\n")
}

// maxStepUps bounds init's browser logins: one per level the backend names,
// and the session gate and a sensitive-action rule are the two that can.
const maxStepUps = 2

// stepUpLogin is init's one interactive login: a browser login at the level
// the backend named, saved over the stored login exactly as `auth` saves one,
// so the next run refreshes a login that already carries the second factor.
// It needs a terminal and a browser on this machine.
//
// The browser may hold someone else's OpenBox session, and the provider
// would then hand back that account. A login for anyone but the account the
// stored login belongs to is refused before anything is written: saving it
// would enrol the agent under the wrong owner, and replacing the stored
// login would revoke the developer's own.
func (a *app) stepUpLogin(backendURL string, need backend.Assurance, email, subject string) (token, newEmail string, code int) {
	alias, _, err := devconfig.ResolveOrganizationWithSource()
	if err != nil {
		return "", "", a.errorf("%v\n  Nothing was installed.", err)
	}
	envPath, err := devconfig.OrgEnvFilePath()
	if err != nil {
		return "", "", a.errorf("%v\n  Nothing was installed.", err)
	}
	d, err := devconfig.CurrentDeployment()
	if err != nil || (devconfig.RequireEnrollment && (d.Backend != backendURL || d.Organization != alias)) {
		return "", "", a.errorf("%v", devconfig.ErrEnrollment)
	}
	res, err := a.newStepUpLogin(context.Background(), backendURL, alias, devicelogin.StepUp{ACR: need.ACR, LoginHint: email})
	if err != nil {
		traceAuthStep("step_up_failed", need.ACR)
		return "", "", a.errorf("%v\n  %s", err, mfaRemedy("you", need))
	}
	if subject != "" && res.Subject != subject {
		traceAuthStep("step_up_failed", "different_account")
		return "", "", a.errorf("the browser logged in as %s, but the saved login belongs to %s.\n"+
			"  Nothing was installed and the saved login was left as it was.\n"+
			"  Sign out of OpenBox in that browser (or use a private window), then run `openbox init` again.",
			firstNonEmptyStr(res.Email, "another account"), firstNonEmptyStr(email, "another account"))
	}
	if code := a.saveLogin(envPath, d, d, res); code != exitOK {
		return "", "", code
	}
	traceAuthStep("step_up_saved", need.ACR)
	return res.AccessToken, res.Email, exitOK
}

// mfaRemedy is what a developer the MFA policy covers is told when init
// could not enrol with a login carrying the second factor.
func mfaRemedy(who string, need backend.Assurance) string {
	factor := "an authenticator app or a passkey"
	if need.Passkey {
		factor = "a passkey or security key (an authenticator app is not enough for this)"
	}
	return fmt.Sprintf("Your organization requires multi-factor authentication for %s to enrol a developer agent. "+
		"Nothing was installed. Set up %s in OpenBox (My Account), then run "+
		"`openbox init` again at a terminal on a machine with a browser, and complete the second factor when it asks.", who, factor)
}
