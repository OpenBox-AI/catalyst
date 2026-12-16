package providers

import (
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// The settings files the command layer names, audits, guards and cleans
// are read from the one declared set (devconfig.GuardedSettings) that
// self-protection also reads, so the hook guard and the hook gate cannot
// disagree about which file a tool reads its hooks from.

// guardedSettings is the declared set for this process's home and
// environment.
func guardedSettings() []devconfig.Location {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	return devconfig.GuardedSettings(home, os.Getenv)
}

// ClaudeUserSettingsPath is the user-wide hook file an install registers
// in, so the command layer can name and audit it without importing the
// adapter.
func ClaudeUserSettingsPath() string {
	return devconfig.GuardedSetting(guardedSettings(), string(provider.ClaudeCode), "settings.json", devconfig.ScopeUser)
}

// ClaudeProjectSettingsPath is a project's own hook file (its local scope).
func ClaudeProjectSettingsPath(projectDir string) string {
	return filepath.Join(projectDir, devconfig.GuardedSetting(guardedSettings(), string(provider.ClaudeCode), "settings.local.json", devconfig.ScopeLocal))
}

// ClaudeProjectHookFiles are the hook settings files of the project rooted
// at projectDir, every project and local scope Claude Code reads: the files
// the hook guard keeps free of a hook-disabling key.
func ClaudeProjectHookFiles(projectDir string) []string {
	var out []string
	for _, l := range guardedSettings() {
		if l.Provider == string(provider.ClaudeCode) && l.Relative() {
			out = append(out, filepath.Join(projectDir, l.Path))
		}
	}
	return out
}

// CodexHooksPath is where the Codex adapter keeps its hook file (under
// CODEX_HOME when set), so an uninstall can look where the install wrote
// without importing the adapter.
func CodexHooksPath() string {
	return devconfig.GuardedSetting(guardedSettings(), string(provider.Codex), "hooks.json", devconfig.ScopeConfigured, devconfig.ScopeUser)
}

// CodexConfigTOMLPath is where the Codex adapter writes its owned [otel]
// block, so the command layer can look where an install wrote (or would
// write) it without importing the adapter.
func CodexConfigTOMLPath() string {
	return devconfig.GuardedSetting(guardedSettings(), string(provider.Codex), "config.toml", devconfig.ScopeConfigured, devconfig.ScopeUser)
}

// MuseSettingsPath is Muse's user-wide settings file, where an install
// registers its hooks, so uninstall and doctor can look there without
// importing the adapter.
func MuseSettingsPath() string {
	return devconfig.GuardedSetting(guardedSettings(), string(provider.Muse), "settings.json", devconfig.ScopeUser)
}
