package codex

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	providerspi "github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// CredentialRef is the install-time seam's credential coordinate type (shared
// provider SPI; INV-1: it carries coordinates + the non-secret DID only, never
// the obx_ key or Ed25519 seed value).
type CredentialRef = providerspi.CredentialRef

// `my-audit-log && "/usr/bin/openbox" hook codex PreToolUse`) is foreign; its
// added functionality must survive re-install; so a substring test is not
// enough; isOpenBoxHandler parses the command instead of scanning it.
var ownedInvocation = regexp.MustCompile(`^hook (?:codex|claude-code) (?:--managed )?[A-Za-z]+$`)

// The four hot hooks get a small explicit bound so a wedged hook can never
// stall a tool call for long.
//
// SessionEnd is not ours to choose: Codex clamps it to 3 s and logs that it did
// ("clamping SessionEnd hook timeout to 3s in <hooks.json>", measured on
// codex-cli 0.150.0-alpha.8). Registering anything larger
// was fiction -- the value in the file was 15, the enforced ceiling was 3, and
// the engine's own drain budget sat above both. Ask for exactly what we get.
//
// Losing the old headroom costs no events. Egress cadence does not depend on
// this hook: every non-SessionEnd hook already fires a RealtimeTrigger (2 s
// debounce), and whatever the SessionEnd flush cannot drain stays spooled for
// the next hook's FlushOrSweep carry-over sweep.
const (
	hotHookTimeoutSec        = 5
	preToolUseHookTimeoutSec = 30
	sessionEndHookTimeoutSec = 3
)

// Installer writes the non-secret dev config, delegated from the install
// command (the provider seam). OpenBox's Codex hooks live in the admin-owned
// requirements.toml, which only the elevated admin step writes
// (MergeManagedRequirements).
type Installer struct {
	ConfigPath   string // where the dev config is written (default: DefaultConfigPath())
	EngineBinary string // absolute engine path the managed hooks run
}

// Name is the provider this installer serves.
func (Installer) Name() providerspi.Name { return providerspi.Codex }

// Available reports that the Codex adapter is built (not the stub).
func (Installer) Available() bool { return true }

// Install writes the dev config. Idempotent.
func (i Installer) Install(ref CredentialRef) error {
	if ref.AgentID == "" {
		return fmt.Errorf("codex install: CredentialRef.AgentID is required")
	}
	return i.writeConfig(ref)
}

// hookedEvents are the Codex events this installer maintains entries for.
// Every other key in the file, at any depth, is somebody else's.
//
// Adding one here is three lockstep edits -- this slice, a HookName const, and a
// RunHook branch -- and uninstall follows for free, because hookremove.go
// iterates this same slice. Adding an event anywhere else leaves an orphan hook
// behind after `openbox uninstall`.
var hookedEvents = []HookName{
	HookSessionStart, HookUserPromptSubmit, HookPreToolUse, HookPermissionRequest,
	HookPostToolUse, HookStop, HookSubagentStart, HookSubagentStop,
	HookPreCompact, HookPostCompact, HookSessionEnd,
}

// hooksEventPath addresses one event inside the hooks object. The names are
// closed Go constants and none carries gjson path syntax, which
// TestHookedEventNamesCarryNoPathSyntax holds rather than an escaper nothing
// would ever exercise.
func hooksEventPath(ev HookName) string { return "hooks." + string(ev) }

type matcherGroup struct {
	Matcher *string           `json:"matcher,omitempty"`
	Hooks   []json.RawMessage `json:"hooks"`
}

func isOpenBoxHandler(raw json.RawMessage) bool {
	var h struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	}
	if json.Unmarshal(raw, &h) != nil || h.Type != "command" {
		return false
	}
	_, rest, ok := stripEngineToken(strings.TrimSpace(h.Command))
	return ok && ownedInvocation.MatchString(rest)
}

// stripEngineToken splits `"<engine>" hook codex X` into its two halves, so
// the shape is parsed once: handlerEngine wants the engine, isOpenBoxHandler
// wants the rest.
func stripEngineToken(cmd string) (engine, rest string, ok bool) {
	if cmd == "" {
		return "", "", false
	}
	if cmd[0] == '"' {
		end := strings.IndexByte(cmd[1:], '"')
		if end < 0 {
			return "", "", false // unterminated quote; not our shape
		}
		return cmd[1 : end+1], strings.TrimSpace(cmd[end+2:]), true
	}
	if i := strings.IndexByte(cmd, ' '); i >= 0 {
		return cmd[:i], strings.TrimSpace(cmd[i+1:]), true
	}
	return cmd, "", true // a bare single token carries no hook invocation
}

// gatedHooks is the one source of truth for which Codex hook classes run the
// enforcement gate (RunHook's own `gated` check, hookrun.go) and therefore
// need the raised ceiling at install time (timeoutFor, below): PreToolUse
// and PermissionRequest can each hold for a real approval decision (a
// tighter bound would time out mid-decision and fail the call open, which
// is the one outcome this surface must never produce), and UserPromptSubmit
// budgets its own evaluation off this SAME ceiling (evaluator.Ceiling,
// shared across every gated class) -- an install still at the old 5s bound
// would kill the hook mid-evaluation (or mid gate-drain) while the
// evaluator itself still believes it has up to 30s. Defining the gated set
// independently in two places let them drift; this is read by both.
var gatedHooks = map[HookName]bool{
	HookPreToolUse:        true,
	HookPermissionRequest: true,
	HookUserPromptSubmit:  true,
}

// Gated reports whether hook runs the enforcement gate.
func (h HookName) Gated() bool { return gatedHooks[h] }

func timeoutFor(ev HookName) int {
	switch {
	case ev == HookSessionEnd:
		return sessionEndHookTimeoutSec
	case ev.Gated():
		return preToolUseHookTimeoutSec
	}
	return hotHookTimeoutSec
}

func (i Installer) writeConfig(ref CredentialRef) error {
	if err := devconfig.WriteConfig(i.configPath(), providerspi.ConfigUpdate(ref)); err != nil {
		return fmt.Errorf("codex install: %w", err)
	}
	return nil
}

func (i Installer) configPath() string { return devconfig.InstallConfigPath(i.ConfigPath) }

// (Repo-level .codex/hooks.json and config.toml [hooks] are alternative
// locations this installer deliberately does not touch.)
func defaultHooksPath() string {
	return filepath.Join(defaultCodexHome(), "hooks.json")
}

func defaultCodexHome() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	return devconfig.CodexHome(home, os.Getenv)
}
