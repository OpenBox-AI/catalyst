package lms

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fixtureProviders installs both CLIs as failing stubs with API-key sign-in,
// so selection and readiness never run a real provider.
func fixtureProviders(t *testing.T) string {
	t.Helper()
	dir := fixtureCLI(t, Claude, "exit 99")
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nexit 99\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_API_KEY", "fixture")
	return dir
}

func TestCheckerFollowsOnlyTheToolsOwnSetting(t *testing.T) {
	opus := Selection{Provider: Claude, Model: "claude-opus-5-5", Effort: "high"}
	luna := Selection{Provider: Codex, Model: "gpt-6-luna", Effort: "medium"}
	for _, tc := range []struct {
		name  string
		tool  string
		saved map[string]Selection
		want  Selection
	}{
		{name: "Claude, nothing saved", tool: Claude, want: Selection{Provider: Claude, Model: "claude-sonnet-5-5", Effort: "low"}},
		{name: "Codex, nothing saved", tool: Codex, want: BuiltinPair(Codex)},
		{name: "Claude, saved Opus at high effort", tool: Claude, saved: map[string]Selection{Claude: opus}, want: opus},
		{name: "Codex, same provider", tool: Codex, saved: map[string]Selection{Codex: {Provider: Codex, Model: "codex-custom", Effort: "low"}}, want: Selection{Provider: Codex, Model: "codex-custom", Effort: "low"}},
		{name: "Codex checked by Claude", tool: Codex, saved: map[string]Selection{Codex: opus}, want: opus},
		{name: "Claude checked by Codex", tool: Claude, saved: map[string]Selection{Claude: luna}, want: luna},
		{name: "empty provider means same tool", tool: Codex, saved: map[string]Selection{Codex: {Model: "codex-custom", Effort: "low"}}, want: Selection{Provider: Codex, Model: "codex-custom", Effort: "low"}},
		{name: "another tool's choice is ignored", tool: Claude, saved: map[string]Selection{Codex: opus}, want: BuiltinPair(Claude)},
		{name: "a default model is not a checker", tool: Codex, saved: map[string]Selection{}, want: BuiltinPair(Codex)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := InferenceConfig{Default: opus, Agents: tc.saved}
			if got := cfg.Checker(tc.tool); got != tc.want {
				t.Fatalf("Checker(%s) = %+v, want %+v", tc.tool, got, tc.want)
			}
		})
	}
}

func TestResolveCheckerIgnoresLaunchingAgentAndDefault(t *testing.T) {
	fixtureProviders(t)
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CODEX_THREAD_ID", "thread")
	opus := Selection{Provider: Claude, Model: "claude-opus-5-5", Effort: "high"}
	if err := SaveInference(InferenceConfig{Default: BuiltinPair(Claude), Agents: map[string]Selection{Codex: opus}}); err != nil {
		t.Fatal(err)
	}
	if got := ResolveChecker(t.Context(), Codex); got != opus {
		t.Fatalf("Codex checker = %+v, want %+v", got, opus)
	}
	if got := ResolveChecker(t.Context(), Claude); got != BuiltinPair(Claude) {
		t.Fatalf("Claude checker = %+v", got)
	}
	if got := ResolveChecker(t.Context(), ""); got.Provider != "" || got.Reason == "" {
		t.Fatalf("no tool must not resolve a checker: %+v", got)
	}
}

// A signed-out checker provider reports not ready; it never falls back to the
// tool's own vendor.
func TestSignedOutCrossVendorCheckerIsNotReady(t *testing.T) {
	fixtureProviders(t)
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "absent"))
	opus := Selection{Provider: Claude, Model: "claude-opus-5-5", Effort: "high"}
	if err := SaveInference(InferenceConfig{Agents: map[string]Selection{Codex: opus}}); err != nil {
		t.Fatal(err)
	}
	sel := ResolveChecker(t.Context(), Codex)
	if sel != opus {
		t.Fatalf("checker = %+v, want %+v", sel, opus)
	}
	st := providerStatus(t.Context(), sel)
	if st.State == StateAvailable || st.Selection.Provider != Claude || !strings.Contains(st.Reason, "claude") {
		t.Fatalf("signed-out Claude checker status = %+v", st)
	}
}

func TestResolveDefault(t *testing.T) {
	triple := Selection{Provider: Codex, Model: "gpt-6-luna", Effort: "high"}
	for _, tc := range []struct {
		name string
		file string
		want Selection
	}{
		{name: "no file", want: Selection{}},
		{name: "unset", file: `{"agents":{}}`, want: Selection{}},
		{name: "legacy auto seeds nothing", file: `{"default_provider":"auto"}`, want: Selection{}},
		{name: "legacy codex", file: `{"default_provider":"codex"}`, want: BuiltinPair(Codex)},
		{name: "legacy claude", file: `{"default_provider":"claude-code"}`, want: BuiltinPair(Claude)},
		{name: "saved triple", file: `{"default":{"provider":"codex","model":"gpt-6-luna","effort":"high"}}`, want: triple},
		{name: "saved triple wins over legacy", file: `{"default_provider":"claude-code","default":{"provider":"codex","model":"gpt-6-luna","effort":"high"}}`, want: triple},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fixtureProviders(t)
			t.Setenv("CLAUDECODE", "1")
			if tc.file != "" {
				if err := os.WriteFile(filepath.Join(dir, "inference.json"), []byte(tc.file), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got := ResolveDefault(t.Context())
			if tc.want.Provider == "" {
				if got.Provider != "" || !strings.Contains(got.Reason, "choose a default model") {
					t.Fatalf("unset default must ask for a choice, got %+v", got)
				}
				return
			}
			if got != tc.want {
				t.Fatalf("default = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A file written by the previous build keeps every checker it had and seeds
// the default model; the next save drops the legacy key.
func TestLegacyInferenceFileLoadsUnchanged(t *testing.T) {
	dir := fixtureProviders(t)
	legacy := `{"default_provider":"codex","agents":{"claude-code":{"provider":"claude-code","model":"claude-custom","effort":"low"},"codex":{"provider":"codex","model":"codex-custom","effort":"medium"}}}`
	path := filepath.Join(dir, "inference.json")
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadInference()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Checker(Claude); got != (Selection{Provider: Claude, Model: "claude-custom", Effort: "low"}) {
		t.Fatalf("Claude checker changed: %+v", got)
	}
	if got := cfg.Checker(Codex); got != (Selection{Provider: Codex, Model: "codex-custom", Effort: "medium"}) {
		t.Fatalf("Codex checker changed: %+v", got)
	}
	if cfg.Default != BuiltinPair(Codex) {
		t.Fatalf("default not seeded from legacy provider: %+v", cfg.Default)
	}
	for range 2 {
		if err := SaveInference(cfg); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "default_provider") || !strings.Contains(string(b), `"default"`) {
			t.Fatalf("saved file must carry only the default triple:\n%s", b)
		}
		if cfg, err = LoadInference(); err != nil || cfg.Default != BuiltinPair(Codex) {
			t.Fatalf("reload: %+v %v", cfg.Default, err)
		}
	}
}

func TestProviderStatusesStayProviderKeyed(t *testing.T) {
	fixtureProviders(t)
	opus := Selection{Provider: Claude, Model: "claude-opus-5-5", Effort: "high"}
	cfg := InferenceConfig{Agents: map[string]Selection{
		Codex:  opus,
		Claude: {Provider: Claude, Model: "claude-custom", Effort: "low"},
	}}
	rows := ProviderStatuses(t.Context(), cfg)
	var providers []string
	for _, r := range rows {
		providers = append(providers, r.Selection.Provider)
	}
	if strings.Join(providers, ",") != Claude+","+Codex+","+Muse {
		t.Fatalf("rows must be one per provider, got %v", providers)
	}
	if rows[0].Selection != cfg.Agents[Claude] {
		t.Fatalf("Claude row must keep Claude's own saved pair: %+v", rows[0].Selection)
	}
	if rows[1].Selection != BuiltinPair(Codex) {
		t.Fatalf("Codex row must not show Codex's cross-vendor checker: %+v", rows[1].Selection)
	}
}

// A tool OpenBox cannot check through has no built-in pair: it is never
// silently given another vendor's.
func TestToolWithoutBuiltinPairAsksForAChecker(t *testing.T) {
	if got := BuiltinPair("other-tool"); got != (Selection{}) {
		t.Fatalf("BuiltinPair(other-tool) = %+v", got)
	}
	got := InferenceConfig{}.Checker("other-tool")
	if got.Provider != "" || !strings.Contains(got.Reason, "other-tool") {
		t.Fatalf("Checker(other-tool) = %+v", got)
	}
}

// With nothing saved, each tool is checked by itself.
func TestEachToolChecksItselfByDefault(t *testing.T) {
	for _, tool := range []string{Claude, Codex, Muse} {
		if got := (InferenceConfig{}).Checker(tool); got.Provider != tool || got.Model == "" || got.Effort == "" {
			t.Fatalf("Checker(%s) = %+v", tool, got)
		}
		if !IsCheckerProvider(tool) {
			t.Fatalf("%s is not a checker provider", tool)
		}
	}
}

// A legacy provider-only default seeds the default model only; Muse sessions
// follow the new rule and are checked by Muse, and nothing is written as if
// the developer had chosen another checker for Muse.
func TestLegacyDefaultLeavesMuseCheckedByMuse(t *testing.T) {
	dir := fixtureProviders(t)
	path := filepath.Join(dir, "inference.json")
	if err := os.WriteFile(path, []byte(`{"default_provider":"claude-code"}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadInference()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Checker(Muse); got != BuiltinPair(Muse) {
		t.Fatalf("Muse checker = %+v", got)
	}
	if err := SaveInference(cfg); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), `"agents"`) {
		t.Fatalf("upgrade wrote a checker choice: %s", b)
	}
}

// Offline, the model list still holds every saved pair on that provider, so
// re-saving one is not refused.
func TestOfflineCatalogKeepsSavedPairs(t *testing.T) {
	fixtureProviders(t)
	cfg := InferenceConfig{
		Default: Selection{Provider: Claude, Model: "claude-default-model", Effort: "low"},
		Agents:  map[string]Selection{Codex: {Provider: Claude, Model: "claude-cross-model", Effort: "medium"}},
	}
	var models []string
	for _, m := range Catalog(t.Context(), Claude, cfg) {
		models = append(models, m.Model)
	}
	for _, want := range []string{BuiltinPair(Claude).Model, "claude-default-model", "claude-cross-model"} {
		if !slices.Contains(models, want) {
			t.Fatalf("offline catalog %v lacks %s", models, want)
		}
	}
}
