package providers

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	claudecode "github.com/openbox-ai/openbox-shift-left/internal/adapters/claude-code"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/codex"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/muse"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// The admin-owned hooks, re-declared here so command code can install, check
// and remove them without importing an adapter: each adapter owns its own
// document format; this is the one switch over them.

// EngineSource is the openbox binary an install copies into the
// administrator-owned engine (devconfig.AdminEnginePath), which every managed
// hook runs: the stable CLI a setup transaction installs, or else the running
// binary. Hooks never run this copy: the developer can replace it.
func EngineSource() (string, error) {
	if stable := setuptransaction.EnginePath(); stable != "" {
		return filepath.Clean(stable), nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Clean(exe), nil
}

// ManagedHome is the --home a provider's managed hooks carry: Muse's, when the
// OpenBox home is not the default (Muse clears a hook's environment). "" for
// every other provider and for the default home.
func ManagedHome(name string) string {
	if provider.Name(name) == provider.Muse {
		return muse.BakedHome()
	}
	return ""
}

// MergeManagedHooks returns provider's managed document with OpenBox's entries
// for engine (and home, Muse only) merged in, every byte that is not
// OpenBox's kept.
func MergeManagedHooks(name string, before []byte, engine, home string) ([]byte, error) {
	switch provider.Name(name) {
	case provider.ClaudeCode:
		out, _, err := claudecode.MergeManagedHooks(before, engine)
		return out, err
	case provider.Codex:
		return codex.MergeManagedRequirements(before, engine)
	case provider.Muse:
		return muse.MergeManagedHooks(before, engine, home)
	default:
		return nil, unknownProvider(name)
	}
}

// RemoveManagedHooks returns provider's managed document without OpenBox's
// entries, and whether it held any.
func RemoveManagedHooks(name string, before []byte) ([]byte, bool, error) {
	switch provider.Name(name) {
	case provider.ClaudeCode:
		out, removed, err := claudecode.RemoveOwnedHooks(before)
		return out, len(removed) > 0, err
	case provider.Codex:
		return codex.RemoveManagedRequirements(before)
	case provider.Muse:
		out, removed, err := muse.RemoveManagedHooks(before)
		return out, len(removed) > 0, err
	default:
		return nil, false, unknownProvider(name)
	}
}

// ManagedHooksInstalled reports whether provider's managed document holds
// OpenBox's complete managed install (for home, Muse only). Codex's also
// needs the hooks feature pinned on.
func ManagedHooksInstalled(name string, doc []byte, home string) bool {
	switch provider.Name(name) {
	case provider.ClaudeCode:
		return claudecode.ManagedHooksInstalled(doc)
	case provider.Codex:
		return codex.ManagedRequirementsInstalled(doc) && codex.ManagedHooksPinned(doc)
	case provider.Muse:
		return muse.ManagedHooksInstalled(doc, home)
	default:
		return false
	}
}

// ManagedHookEngines are the engine paths provider's OpenBox handlers in a
// hooks document run, each once.
func ManagedHookEngines(name string, doc []byte) []string {
	switch provider.Name(name) {
	case provider.ClaudeCode:
		return claudecode.ManagedHookEngines(doc)
	case provider.Codex:
		return codex.ManagedRequirementsEngines(doc)
	case provider.Muse:
		return muse.ManagedHookEngines(doc)
	default:
		return nil
	}
}

// ManagedHooksAt reports a complete managed install (ManagedHooksInstalled)
// whose every OpenBox handler runs engine and nothing else.
func ManagedHooksAt(name string, doc []byte, engine, home string) bool {
	if engine == "" || !ManagedHooksInstalled(name, doc, home) {
		return false
	}
	engines := ManagedHookEngines(name, doc)
	for _, e := range engines {
		if e != engine {
			return false
		}
	}
	return len(engines) > 0
}

// ManagedHooksOutdated reports a complete managed install that setup should
// still rewrite, because an older installer wrote its commands.
func ManagedHooksOutdated(name string, doc []byte) bool {
	return provider.Name(name) == provider.Codex && codex.ManagedRequirementsOutdated(doc)
}

// ManagedHooksMentioned is the hook runtime's cheap check: the managed
// document carries at least one of provider's managed handlers. A user-level
// handler stands down while it does, so a hook never runs twice.
func ManagedHooksMentioned(name string, doc []byte) bool {
	return bytes.Contains(doc, []byte("hook "+name+" ")) && managedMarkIn(name, doc)
}

func managedMarkIn(name string, doc []byte) bool {
	switch provider.Name(name) {
	case provider.ClaudeCode:
		return bytes.Contains(doc, []byte("hook claude-code "+claudecode.ManagedHookArg+" "))
	case provider.Codex:
		return bytes.Contains(doc, []byte("hook codex "+codex.ManagedHookArg+" "))
	case provider.Muse:
		// Muse's managed form may carry --home before the mark.
		for _, line := range strings.Split(string(doc), "\n") {
			if strings.Contains(line, "hook muse ") && strings.Contains(line, " "+muse.ManagedHookArg+" ") {
				return true
			}
		}
	}
	return false
}

// UserHooksPath is the developer's own hook file an older, user-level install
// registered provider's hooks in, which a migration empties of OpenBox's
// entries.
func UserHooksPath(name string) (string, error) {
	switch provider.Name(name) {
	case provider.ClaudeCode:
		return ClaudeUserSettingsPath(), nil
	case provider.Codex:
		return CodexHooksPath(), nil
	case provider.Muse:
		return MuseSettingsPath(), nil
	default:
		return "", fmt.Errorf("%w", unknownProvider(name))
	}
}

// AdminEngineOnly reports a tool whose hooks stay in the developer's own
// settings, for want of an administrator-owned file, and run the
// administrator-owned engine from there: Muse on macOS. The agent can still
// take the hooks out, which the hook guard undoes, but it cannot replace what
// they run, and that engine takes the tool's enrollment from the
// administrator's record.
func AdminEngineOnly(name string) bool {
	return runtime.GOOS == "darwin" && provider.Name(name) == provider.Muse && !devconfig.ManagedHooksFileHere(name).HasLane()
}

// UserHooksAtAdminEngine reports whether an AdminEngineOnly tool's own
// settings hold OpenBox's complete hooks, all at that engine.
func UserHooksAtAdminEngine(name string) bool {
	if !AdminEngineOnly(name) {
		return false
	}
	raw, err := os.ReadFile(MuseSettingsPath())
	return err == nil && muse.UserHooksAt(raw, devconfig.AdminEnginePath())
}

// PointUserHooksAtAdminEngine makes them so.
func PointUserHooksAtAdminEngine(name string) error {
	if !AdminEngineOnly(name) {
		return fmt.Errorf("%s does not run the administrator-owned engine from its own settings", name)
	}
	return muse.PointUserHooks(devconfig.AdminEnginePath())
}
