package devconfig

import (
	"os"
	"path/filepath"
	"strings"
)

// A hook answers for the account, but the agent it governs chooses the
// environment it starts in: a project's own settings can set variables for
// every hook. So on an account with an install, the administrator-owned
// engine, and any released engine a user-level hook runs, takes its home, its identity and the folders its decisions are kept
// in from the account, never from the environment. An administrator who needs
// the environment to decide says so in the managed config
// (allow_environment_override).

// pinnedEnv are the variables that would move a pinned hook to another
// identity, deployment or mode, or its enforcement state to another folder.
// The certificate variables are here because Go replaces the system's trusted
// certificates with theirs on every system: with a proxy, that would let a
// project answer for the pinned server.
// Names owned by packages that import this one are spelled out here.
var pinnedEnv = []string{
	EnvConfigPath, EnvMode, EnvOrganization,
	EnvAgentID, EnvAPIKeyDirect, EnvWorkloadPrivateKey, EnvBaseURL, EnvBackendURL,
	EnvHaltDir, EnvEnforcementFile, EnvPendingApprovalDir, EnvSpoolDir, EnvSpoolRoot, EnvCheckReads,
	"OPENBOX_SESSION_DIR", "OPENBOX_ADVISORY_FILE", "OPENBOX_TRACE_DIR", "OPENBOX_SNAPSHOTS",
	"SSL_CERT_FILE", "SSL_CERT_DIR",
}

// proxyEnv are followed, because a network can require its proxy. Without a
// certificate the system trusts, a proxy can stop a policy check, which then
// denies, but cannot read or answer one.
var proxyEnv = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"}

// accountPin is what PinManagedEnvironment decided for this process.
var accountPin struct {
	// configBase replaces the per-user config folder; "" when not pinned.
	configBase string
	// suppliedHome is the OPENBOX_HOME this process started with.
	suppliedHome string
	// suppliedConfigDir is what SuppliedConfigDir returns.
	suppliedConfigDir string
}

// SuppliedHome is the OPENBOX_HOME this process was started with, which is
// also the one a command the agent runs inherits: not the pinned home.
func SuppliedHome() string {
	if accountPin.configBase != "" {
		return accountPin.suppliedHome
	}
	return os.Getenv(EnvHome)
}

// accountHome stands in for the account's home directory. Empty in
// production; only a test's linker flags set it, so a compiled engine under
// test never reads the real account's install.
var accountHome string

// AccountHome is the home directory the operating system records for the
// account running this process, whatever HOME or USERPROFILE says.
func AccountHome() (string, error) {
	if accountHome != "" {
		return accountHome, nil
	}
	if managedRoot != "" {
		return os.UserHomeDir() // a test machine without an account home of its own
	}
	return recordedHomeFn()
}

// recordedHomeFn is recordedHome; a seam for tests.
var recordedHomeFn = recordedHome

// Enrolled reports whether home holds an organization enrollment for any
// tool. A dev.json that cannot be read counts, and so does a credential file
// without one: either is an enrollment that broke. The organization's own
// files do not count: a login with no enrolled tool, which a switch to
// standalone mode also leaves behind, gives no tool an identity to keep.
// The credential file is only looked for, never read: a hook reads no secret
// on its way to a decision.
func Enrolled(home string) bool {
	for _, tool := range ManagedProviders() {
		dir := filepath.Join(home, tool)
		cfg, err := Load(filepath.Join(dir, "dev.json"))
		if err != nil || cfg.DID != "" || registeredCloud(cfg.Mode, cfg.AgentID) {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(cfg.Mode), ModeStandalone) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, ".env")); err == nil {
			return true
		}
	}
	return false
}

// personalInstall reports whether home holds a personal (standalone) install
// for any tool. It has no enrollment to lose, but its self-protection, rules,
// halts and safety settings are kept in that home all the same.
func personalInstall(home string) bool {
	for _, tool := range ManagedProviders() {
		cfg, err := Load(filepath.Join(home, tool, "dev.json"))
		if err == nil && strings.EqualFold(strings.TrimSpace(cfg.Mode), ModeStandalone) {
			return true
		}
	}
	return false
}

// installed reports whether home holds an install a managed hook must keep:
// an enrollment or a personal install.
func installed(home string) bool { return Enrolled(home) || personalInstall(home) }

// EnvironmentOverrideAllowed reports the administrator's setting that lets the
// environment choose a managed hook's home, identity and state folders. It
// counts only in the managed config, which only an administrator can write.
func EnvironmentOverrideAllowed() bool {
	m := cachedManaged()
	return m.readable && m.cfg.AllowEnvironmentOverride
}

// OrganizationGoverns reports that something other than the environment says an
// organization governs this account: a managed config that fixes cloud mode
// (one that cannot be read counts), an administrator's record of an enrollment
// (enrollmentrecord.go), or an enrollment in the account's home or
// in the one this process uses. An account whose home cannot be looked up
// counts too, because nothing can show it is not enrolled. A managed hook with
// no identity denies then.
// Without either it is another account on a shared machine, or what a personal
// uninstall left behind, and nothing here can say it should have one.
func OrganizationGoverns() bool {
	if mode, locked := ManagedModeLock(); locked {
		if mode == ModeCloud {
			return true
		}
	} else if anyRecordedEnrollment() {
		return true
	}
	if home, err := Home(); err == nil && Enrolled(home) {
		return true
	}
	account, err := AccountHome()
	return err != nil || Enrolled(filepath.Join(account, ".openbox"))
}

// followsAccount reports whether this engine, run as a hook, takes its install
// from the account and not from the environment. Every released engine does,
// wherever it is: Muse on Linux has no administrator-owned hooks, so it runs
// the developer's copy, as a hook left by an earlier release does. A
// development build outside the administrator's folder keeps the environment,
// which is how contributors and tests give it a home of its own.
func followsAccount() bool { return RunningAdminEngine() || ReleaseBuild() }

// PinManagedEnvironment makes a hook's engine use the account's own install,
// and reports whether it did. home is the directory
// the managed command names (--home), "" for none. It clears pinnedEnv and
// sets OPENBOX_HOME in this process's environment, and must run before
// anything reads a path. It does nothing in a development build, on an account
// with no install, or where the administrator allows the override.
//
// HOME, USERPROFILE, APPDATA and XDG_CONFIG_HOME keep the values they came
// with: the agent's shell expands ~ from them, and the checks must read a
// command the way that shell will.
func PinManagedEnvironment(home string) bool {
	managedHook = RunningAdminEngine()
	if !followsAccount() || EnvironmentOverrideAllowed() {
		return false
	}
	account, err := AccountHome()
	if err != nil {
		return false // OrganizationGoverns denies without an identity; doctor reports it
	}
	if home == "" {
		home = filepath.Join(account, ".openbox")
	}
	if !installed(home) && !anyRecordedEnrollment() {
		return false
	}
	accountPin.suppliedHome = os.Getenv(EnvHome)
	supplied := ConfigDir()
	if accountPin.configBase = recordedConfigFolder(home); accountPin.configBase == "" {
		accountPin.configBase = accountConfigBase(account)
		if supplied != ConfigDir() {
			accountPin.suppliedConfigDir = supplied
		}
	}
	for _, name := range pinnedEnv {
		_ = os.Unsetenv(name)
	}
	_ = os.Setenv(EnvHome, home)
	return true
}

// ManagedHookVariables are the variables a managed hook ignores on an
// account with an install.
func ManagedHookVariables() []string { return append([]string{EnvHome}, pinnedEnv...) }

// environmentOverrides says what the environment of this process would do to
// a managed hook: which variables it ignores, which it follows, and whether
// an administrator allows that. Values are never shown: some are credentials.
func environmentOverrides() []string {
	var out, set []string
	for _, name := range ManagedHookVariables() {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			set = append(set, name)
		}
	}
	account, err := AccountHome()
	if err != nil {
		return []string{"the account's home directory cannot be read (" + err.Error() + "), so managed hooks follow the environment and deny when they find no identity"}
	}
	home := filepath.Join(account, ".openbox")
	if Enrolled(home) {
		out = append(out, proxyNotes()...)
	}
	if installed(home) {
		out = append(out, configFolderNotes(home, account)...)
	}
	if env, err := os.UserHomeDir(); err == nil && CanonicalPath(env) != CanonicalPath(account) {
		set = append(set, "the home directory variable")
	}
	names := strings.Join(set, ", ")
	switch {
	case EnvironmentOverrideAllowed():
		out = []string{"allow_environment_override in " + ManagedConfigPath() + " lets the environment choose the home, identity and state folders of managed hooks"}
		if m := cachedManaged(); !m.locked["base_url"] || !m.locked["backend_url"] {
			out[0] += "; lock base_url and backend_url there, or it also chooses the server"
		}
		if names != "" {
			out = append(out, "set here and followed by managed hooks: "+names)
		}
		return out
	case names == "":
		return out
	case Enrolled(home):
		return append(out, "set here and ignored by managed hooks, because this account is enrolled: "+names)
	case personalInstall(home):
		return append(out, "set here and ignored by managed hooks, because this account has a personal install: "+names)
	case Enrolled(suppliedOrDefaultHome()):
		return []string{"the enrollment is only in the home the environment names, so managed hooks follow: " + names + "; lock mode, base_url and backend_url in the managed config"}
	case personalInstall(suppliedOrDefaultHome()):
		return []string{"the personal install is only in the home the environment names, so managed hooks follow: " + names + "; run `openbox init` without OPENBOX_HOME to keep them on this account"}
	case explicitWorkload():
		return []string{"set here and followed by managed hooks, because this account has no stored enrollment: " + names}
	}
	return nil
}

// proxyNotes names what an enrolled account's hooks do with the proxy.
func proxyNotes() (out []string) {
	var proxies []string
	for _, name := range proxyEnv {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			proxies = append(proxies, name)
		}
	}
	if len(proxies) > 0 {
		out = append(out, "set here and followed by managed hooks: "+strings.Join(proxies, ", ")+"; the proxy can stop a policy check, which then denies, but cannot read one")
	}
	return out
}

// configFolderNotes names a config folder the environment moved and the
// account's managed hooks do not use.
func configFolderNotes(home, account string) (out []string) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		uses := recordedConfigFolder(home)
		if uses == "" {
			uses = accountConfigBase(account)
		}
		if filepath.Clean(xdg) != filepath.Clean(uses) {
			out = append(out, "XDG_CONFIG_HOME names another config folder than managed hooks use ("+uses+"), so commits and services can miss their sessions; if it is yours, run `openbox init` again to record it")
		}
	}
	return out
}

func suppliedOrDefaultHome() string {
	home, _ := Home()
	return home
}
