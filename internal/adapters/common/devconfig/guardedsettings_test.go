package devconfig

import (
	"path/filepath"
	"slices"
	"testing"
)

// The set pins what each governed tool documents as a settings file it
// reads hooks from: a location a provider reads but nobody declared is
// unguarded, so a change here must be deliberate.
func TestGuardedSettingsPinsEachProvidersFiles(t *testing.T) {
	home := filepath.Join(t.TempDir(), "h")
	env := map[string]string{}
	got := func() []string {
		var out []string
		for _, l := range GuardedSettings(home, func(k string) string { return env[k] }) {
			out = append(out, l.Provider+" "+string(l.Scope)+" "+filepath.ToSlash(l.Path))
		}
		return out
	}
	h := filepath.ToSlash(home)
	want := []string{
		"claude-code user " + h + "/.claude/settings.json",
		"claude-code project .claude/settings.json",
		"claude-code local .claude/settings.local.json",
		"codex user " + h + "/.codex/hooks.json",
		"codex project .codex/hooks.json",
		"codex user " + h + "/.codex/config.toml",
		"codex project .codex/config.toml",
		"muse user " + h + "/.config/muse/settings.json",
	}
	if m := ManagedHooksFileHere("claude-code").Path; m != "" {
		want = slices.Insert(want, 3, "claude-code managed "+filepath.ToSlash(m))
	}
	if g := got(); !slices.Equal(g, want) {
		t.Fatalf("set\n got %q\nwant %q", g, want)
	}

	cfg, codex := filepath.Join(t.TempDir(), "cfg"), filepath.Join(t.TempDir(), "cx")
	env["CLAUDE_CONFIG_DIR"], env["CODEX_HOME"] = cfg, codex
	g := got()
	for _, w := range []string{
		"claude-code configured " + filepath.ToSlash(filepath.Join(cfg, "settings.json")),
		"claude-code configured " + filepath.ToSlash(filepath.Join(cfg, "settings.local.json")),
		"codex configured " + filepath.ToSlash(filepath.Join(codex, "hooks.json")),
		"codex configured " + filepath.ToSlash(filepath.Join(codex, "config.toml")),
	} {
		if !slices.Contains(g, w) {
			t.Errorf("with the variables set, missing %q in %q", w, g)
		}
	}
}

// A project location is relative and every other one is absolute; with no
// home the user locations are left out rather than made relative.
func TestGuardedSettingsShape(t *testing.T) {
	for _, l := range GuardedSettings("", nil) {
		if l.Scope == ScopeUser {
			t.Errorf("no home, yet a user location %q", l.Path)
		}
		relative := l.Scope == ScopeProject || l.Scope == ScopeLocal
		if l.Relative() != relative {
			t.Errorf("%s %s: relative %v", l.Scope, l.Path, l.Relative())
		}
	}
}

// GuardedSetting picks the first scope the set holds: the configured file
// over the user one.
func TestGuardedSettingPicksTheFirstScope(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(t.TempDir(), "cx")
	locs := GuardedSettings(home, func(k string) string {
		if k == "CODEX_HOME" {
			return codex
		}
		return ""
	})
	if got := GuardedSetting(locs, "codex", "hooks.json", ScopeConfigured, ScopeUser); got != filepath.Join(codex, "hooks.json") {
		t.Errorf("codex hooks %q, want the CODEX_HOME one", got)
	}
	if got := GuardedSetting(GuardedSettings(home, nil), "codex", "hooks.json", ScopeConfigured, ScopeUser); got != filepath.Join(home, ".codex", "hooks.json") {
		t.Errorf("codex hooks without CODEX_HOME %q", got)
	}
	if got := GuardedSetting(locs, "cursor", "hooks.json", ScopeUser); got != "" {
		t.Errorf("an undeclared provider got %q", got)
	}
}
