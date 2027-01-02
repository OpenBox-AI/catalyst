package devconfig

import (
	"path/filepath"
	"runtime"
	"strings"
)

// OpenBox installs each agent's hooks in that agent's admin-owned managed
// file, which a process running as the developer cannot write. This file is
// the one place those locations are named, for every agent and system:
// install, uninstall, doctor and the hook runtime all read them from here.
//
// The locations are never taken from the environment. The elevated process
// that writes them inherits the developer's environment on Windows, and a
// variable the governed agent can set must not move an administrator's write.

// ManagedFormat is the document format of a managed hooks file.
type ManagedFormat string

const (
	ManagedJSON ManagedFormat = "json"
	ManagedTOML ManagedFormat = "toml"
)

// Managed providers, by the names the hook runtime and installers use.
const (
	managedClaude = "claude-code"
	managedCodex  = "codex"
	managedMuse   = "muse"
)

// ManagedHooksFile is where one agent reads admin-owned hooks on one system.
type ManagedHooksFile struct {
	Provider string
	// Path is the file, or "" when the agent has no admin-owned hooks lane on
	// this system (Muse on macOS and Linux, NoLaneReason says why).
	Path   string
	Format ManagedFormat
	// Verified is false for a location that is documented but has not been
	// shown to run hooks on a real install.
	Verified bool
	// NoLaneReason explains an empty Path.
	NoLaneReason string
}

// HasLane reports whether the agent has an admin-owned hooks file here.
func (m ManagedHooksFile) HasLane() bool { return m.Path != "" }

// MuseNoMacLane is why Muse keeps its user-level install on macOS (and Linux).
const MuseNoMacLane = "Muse 1.4.25 reads admin-owned policy and defaults documents from " +
	"/Library/Application Support/Muse/, but neither can carry hooks, and its managed " +
	"hooks path is a user setting or environment variable, not an admin lane"

// managedRoot prefixes every location on a Unix system and replaces the
// Program Files and ProgramData folders on Windows. Empty in production; only
// a test sets it (SetManagedRootForTest), so no test writes /Library, /etc or
// Program Files.
var managedRoot string

// SetManagedRootForTest points every managed location under dir and returns
// the function that puts it back.
func SetManagedRootForTest(dir string) (restore func()) {
	prev := managedRoot
	managedRoot = dir
	return func() { managedRoot = prev }
}

// SetAccountHomeForTest makes dir the account's home directory and returns the
// function that puts the recorded one back.
func SetAccountHomeForTest(dir string) (restore func()) {
	prev := accountHome
	accountHome = dir
	return func() { accountHome = prev }
}

// ManagedHooksFileFor names the managed hooks file of provider on goos, with
// Windows' known folders at their default locations. For this machine's own
// file use ManagedHooksFileHere, which reads the folders (and Codex's
// registry override) from Windows itself.
func ManagedHooksFileFor(provider, goos string) ManagedHooksFile {
	return managedHooksFile(provider, goos, windowsDefaultFolders)
}

// ManagedHooksFileHere is ManagedHooksFileFor on this machine.
func ManagedHooksFileHere(provider string) ManagedHooksFile {
	return managedHooksFile(provider, runtime.GOOS, hereFolders)
}

// ManagedProviders are the agents OpenBox installs hooks for, in a stable
// order.
func ManagedProviders() []string { return []string{managedClaude, managedCodex, managedMuse} }

// windowsFolders resolves Program Files and ProgramData, and an override path
// for Codex's requirements from the machine policy ("" when none).
type windowsFolders struct {
	programFiles, programData func() string
	codexOverride             func() string
}

// windowsDefaultFolders are Windows' known folders at their default
// locations, for naming another system's paths (ManagedHooksFileFor) and as
// the fallback when Windows cannot say. This machine's own locations come
// from hereFolders, which on Windows reads the known folders themselves.
var windowsDefaultFolders = windowsFolders{
	programFiles:  func() string { return `C:\Program Files` },
	programData:   func() string { return `C:\ProgramData` },
	codexOverride: func() string { return "" },
}

func managedHooksFile(provider, goos string, w windowsFolders) ManagedHooksFile {
	m := ManagedHooksFile{Provider: provider, Format: ManagedJSON}
	if goos == "windows" {
		pf, pd := w.programFiles(), w.programData()
		if managedRoot != "" {
			pf, pd = filepath.Join(managedRoot, "Program Files"), filepath.Join(managedRoot, "ProgramData")
		}
		switch provider {
		case managedClaude:
			m.Path, m.Verified = joinWindows(pf, "ClaudeCode", "managed-settings.json"), false
		case managedCodex:
			m.Format = ManagedTOML
			m.Path = joinWindows(pd, "OpenAI", "Codex", "requirements.toml")
			if o := w.codexOverride(); o != "" && managedRoot == "" {
				m.Path = o
			}
		case managedMuse:
			m.Path = joinWindows(pf, "muse", "hooks.json")
		default:
			return ManagedHooksFile{Provider: provider, NoLaneReason: "not an agent OpenBox installs hooks for"}
		}
		return m
	}
	if goos != "darwin" && goos != "linux" {
		return ManagedHooksFile{Provider: provider, NoLaneReason: "no administrator-owned hooks location is known on " + goos}
	}
	var path string
	switch provider {
	case managedClaude:
		dir := "/etc/claude-code"
		if goos == "darwin" {
			dir = "/Library/Application Support/ClaudeCode"
		}
		path, m.Verified = dir+"/managed-settings.json", goos == "darwin"
	case managedCodex:
		m.Format = ManagedTOML
		path, m.Verified = "/etc/codex/requirements.toml", goos == "darwin"
	case managedMuse:
		m.NoLaneReason = MuseNoMacLane
		return m
	default:
		return ManagedHooksFile{Provider: provider, NoLaneReason: "not an agent OpenBox installs hooks for"}
	}
	if managedRoot != "" {
		path = filepath.Join(managedRoot, filepath.FromSlash(path))
	}
	m.Path = path
	return m
}

// joinWindows joins with backslashes whatever system the code runs on, so a
// Windows location reads the same in a test on macOS.
func joinWindows(base string, parts ...string) string {
	if managedRoot != "" {
		return filepath.Join(append([]string{base}, parts...)...)
	}
	return strings.TrimRight(base, `\/`) + `\` + strings.Join(parts, `\`)
}

// ApprovalKeyPinFor is the administrator-owned file that pins the approval
// signing key on goos: its public key (approvalsig.EncodePublicKey), written by
// the elevated install step from a key it had freshly made, so hooks check
// signatures without reading the Keychain and a key the agent put in the
// Keychain in OpenBox's place signs nothing. Only macOS has one: on Windows the
// approval service writes its own public key (ApprovalServicePublicKeyFile),
// and elsewhere there is no protected store.
func ApprovalKeyPinFor(goos string) string {
	if goos != "darwin" {
		return ""
	}
	path := "/Library/Application Support/OpenBox/approval-key.id"
	if managedRoot != "" {
		return filepath.Join(managedRoot, filepath.FromSlash(path))
	}
	return path
}

// ApprovalServiceKeyFile is where the Windows approval service keeps its
// key, sealed to the machine (DPAPI) and readable by the system account
// alone.
func ApprovalServiceKeyFile() string {
	pd := hereFolders.programData()
	if managedRoot != "" {
		pd = filepath.Join(managedRoot, "ProgramData")
	}
	return joinWindows(pd, "OpenBox", "approval-key.dat")
}

// ApprovalServicePublicKeyFile is where the Windows approval service writes
// its public key, readable by every account and writable by the system account
// alone, so a hook checks a signature without asking the service.
func ApprovalServicePublicKeyFile() string {
	pd := hereFolders.programData()
	if managedRoot != "" {
		pd = filepath.Join(managedRoot, "ProgramData")
	}
	return joinWindows(pd, "OpenBox", "approval-key.pub")
}

// AdminEnginePathFor is the administrator-owned engine on goos: the one
// openbox binary every managed hook runs, by absolute path, so replacing a
// copy in the developer's home changes no managed hook. "" on a system with
// no administrator-owned lane. On Windows, Program Files is this machine's
// known folder, where the managed hook files are written too.
func AdminEnginePathFor(goos string) string {
	switch goos {
	case "windows":
		pf := hereFolders.programFiles()
		if managedRoot != "" {
			pf = filepath.Join(managedRoot, "Program Files")
		}
		return joinWindows(pf, "OpenBox", "openbox.exe")
	case "darwin", "linux":
		path := "/opt/openbox/bin/openbox"
		if goos == "darwin" {
			path = "/Library/Application Support/OpenBox/bin/openbox"
		}
		if managedRoot != "" {
			return filepath.Join(managedRoot, filepath.FromSlash(path))
		}
		return path
	}
	return ""
}

// AdminEnginePath is AdminEnginePathFor this system.
func AdminEnginePath() string { return AdminEnginePathFor(runtime.GOOS) }

// AdminCheckServicePath is the launchd definition of the root service that
// updates the administrator-owned engine without a prompt. "" on any other
// system than macOS.
func AdminCheckServicePath() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	path := "/Library/LaunchDaemons/ai.openbox.check-updates.plist"
	if managedRoot != "" {
		return filepath.Join(managedRoot, filepath.FromSlash(path))
	}
	return path
}

// AdminEngineDowngradeFlagPath is the administrator-owned file with which an
// administrator lets the next install put an older engine in place of the
// administrator-owned one. It holds the exact version allowed, as that
// engine's `openbox version` prints it, and the install that uses it removes
// it. Only an administrator can create it, so the governed agent, running as
// the developer, cannot roll the engine back to a release with a known hole.
func AdminEngineDowngradeFlagPath() string {
	switch runtime.GOOS {
	case "windows":
		pd := hereFolders.programData()
		if managedRoot != "" {
			pd = filepath.Join(managedRoot, "ProgramData")
		}
		return joinWindows(pd, "OpenBox", "allow-engine-downgrade")
	case "darwin", "linux":
		path := "/opt/openbox/allow-engine-downgrade"
		if runtime.GOOS == "darwin" {
			path = "/Library/Application Support/OpenBox/allow-engine-downgrade"
		}
		if managedRoot != "" {
			return filepath.Join(managedRoot, filepath.FromSlash(path))
		}
		return path
	}
	return ""
}

// AdminDevEngineFlagPath is the administrator-owned file with which an
// administrator lets a development build of OpenBox (one linked with no
// signing team) install its engine on macOS. It holds the code directory hash
// of the one engine build allowed; the install accepts no other. Only root can
// create it, so the governed agent, running as the developer, cannot. "" on
// any other system: only macOS checks the engine's code signature.
func AdminDevEngineFlagPath() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	path := "/Library/Application Support/OpenBox/allow-dev-engine"
	if managedRoot != "" {
		return filepath.Join(managedRoot, filepath.FromSlash(path))
	}
	return path
}
