package devconfig

import (
	"path/filepath"
)

// Scope is where a guarded settings file applies.
type Scope string

// The scopes a governed tool reads settings at.
const (
	// ScopeUser is the developer's own file under the home.
	ScopeUser Scope = "user"
	// ScopeProject is a project's shared file, relative to its root.
	ScopeProject Scope = "project"
	// ScopeLocal is a project's untracked file, relative to its root.
	ScopeLocal Scope = "local"
	// ScopeManaged is the machine-wide file an administrator manages.
	ScopeManaged Scope = "managed"
	// ScopeConfigured is a file under a directory an environment variable
	// moved (CLAUDE_CONFIG_DIR, CODEX_HOME).
	ScopeConfigured Scope = "configured"
)

// Location is one settings file a governed tool reads its hooks from: the
// files self-protection refuses to let an agent reach, the files the hook
// guard keeps OpenBox's entries in, and the files an install writes.
type Location struct {
	// Path is absolute, or, for ScopeProject and ScopeLocal, relative to a
	// project root (".claude/settings.json"): any directory may be one.
	Path     string
	Scope    Scope
	Provider string
}

// Relative reports a location that is a pattern under any project root.
func (l Location) Relative() bool { return !filepath.IsAbs(l.Path) }

// Provider names, as provider.Name spells them (provider imports this
// package, so it cannot be imported here).
const (
	providerClaudeCode = "claude-code"
	providerCodex      = "codex"
	providerMuse       = "muse"
)

// GuardedSettings is every settings file a governed tool reads its hooks
// from, for a developer whose home is home, with env resolving the
// variables that move a tool's configuration directory. It is the one
// declaration: each provider lists its own locations here, and a new
// provider is guarded by adding its locations, with no change to the checks
// that read the set. An empty home leaves out the user locations.
//
//   - Claude Code: the user file, the project and local files, the managed
//     file, and both files under CLAUDE_CONFIG_DIR;
//   - Codex: hooks.json and config.toml under the home's .codex, under
//     CODEX_HOME, and in a project's .codex;
//   - Muse Code: its user settings file.
func GuardedSettings(home string, env func(string) string) []Location {
	getenv := func(k string) string {
		if env == nil {
			return ""
		}
		return env(k)
	}
	var out []Location
	add := func(provider string, scope Scope, path string) {
		out = append(out, Location{Path: path, Scope: scope, Provider: provider})
	}
	user := func(provider string, parts ...string) {
		if home != "" {
			add(provider, ScopeUser, filepath.Join(append([]string{home}, parts...)...))
		}
	}

	user(providerClaudeCode, ".claude", "settings.json")
	add(providerClaudeCode, ScopeProject, filepath.Join(".claude", "settings.json"))
	add(providerClaudeCode, ScopeLocal, filepath.Join(".claude", "settings.local.json"))
	if p := ManagedHooksFileHere(providerClaudeCode).Path; p != "" {
		add(providerClaudeCode, ScopeManaged, p)
	}
	if dir := absDir(getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		add(providerClaudeCode, ScopeConfigured, filepath.Join(dir, "settings.json"))
		add(providerClaudeCode, ScopeConfigured, filepath.Join(dir, "settings.local.json"))
	}

	for _, name := range []string{"hooks.json", "config.toml"} {
		user(providerCodex, ".codex", name)
		add(providerCodex, ScopeProject, filepath.Join(".codex", name))
		if dir := absDir(getenv("CODEX_HOME")); dir != "" {
			add(providerCodex, ScopeConfigured, filepath.Join(dir, name))
		}
	}

	user(providerMuse, ".config", "muse", "settings.json")
	return out
}

// absDir is a directory an environment variable names, made absolute
// against the working directory the tool and this process share; "" for
// none or one that cannot be resolved.
func absDir(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	return abs
}

// GuardedSetting is the provider's guarded file named base at the first of
// scopes the set holds, or "": the file a tool reads at that scope, so an
// install, an uninstall and the hook guard address the file the check
// protects.
func GuardedSetting(locs []Location, provider, base string, scopes ...Scope) string {
	for _, s := range scopes {
		for _, l := range locs {
			if l.Provider == provider && l.Scope == s && filepath.Base(l.Path) == base {
				return l.Path
			}
		}
	}
	return ""
}
