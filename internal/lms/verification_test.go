//go:build darwin || linux

package lms

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestVerifySelectionRequiresStructuredResponse(t *testing.T) {
	for _, tc := range []struct {
		name, reply   string
		requireBundle bool
		verified      bool
		code          string
	}{
		{"valid", `{"ok":true}`, false, true, ""},
		{"wrong-value", `{"ok":false}`, false, false, CodeUnparseable},
		{"extra-field", `{"ok":true,"context":"extra"}`, false, false, CodeUnparseable},
		{"expects-bundled", `{"ok":true}`, true, false, CodeModelNotReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loginFixture(t, map[string]string{"claude": `printf '%s\n' '{"type":"result","subtype":"success","model":"test-model","structured_output":` + tc.reply + `}'`})
			s := Selection{Provider: Claude, Model: "test-model", Effort: ModelDefault}
			v := VerifySelection(t.Context(), s, tc.requireBundle)
			if v.Verified != tc.verified || v.SubscriptionVerified || v.Code != tc.code {
				t.Fatalf("unexpected verification = %+v", v)
			}
		})
	}
}

func TestBundledMusePointerRejectsEmbeddedCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		ok        bool
	}{
		{"native", museTestAuth, true},
		{"unknown-field", `{"providers":{"meta":{"storage":"keychain","mechanism":"oauth","api_base_url":"https://api.meta.ai/v1","extra":"fixture-only"}}}`, false},
		{"custom-endpoint", `{"providers":{"meta":{"storage":"keychain","mechanism":"oauth","api_base_url":"https://alternate.test/v1"}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := loginFixture(t, nil)
			museAuth(tc.raw)(root)
			raw, err := bundledMusePointer()
			if (err == nil) != tc.ok {
				t.Fatalf("pointer accepted = %v, want %v", err == nil, tc.ok)
			}
			if tc.ok && string(raw) == tc.raw {
				t.Fatal("verifier copied the original pointer account metadata")
			}
		})
	}
}

func TestBundledClaudeAuthIgnoresAmbientAPIKey(t *testing.T) {
	root := loginFixture(t, map[string]string{"claude": `
[ -z "$ANTHROPIC_API_KEY" ] || exit 8
[ -z "$ANTHROPIC_AUTH_TOKEN" ] || exit 9
printf '%s\n' '{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"max"}'
`})
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "synthetic-token")
	state, mode, reason := bundledAuthStatus(t.Context(), Claude, filepath.Join(root, "claude"))
	if state != SignedIn || mode != AuthSubscription || reason != "" {
		t.Fatalf("state = %q, mode = %q, reason = %q", state, mode, reason)
	}
}

func TestBundledCodexRefusesGlobalInstructionProfile(t *testing.T) {
	root := t.TempDir()
	if err := checkBundledCodexIsolation(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("fixture instructions"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkBundledCodexIsolation(root); err == nil {
		t.Fatal("accepted a profile whose global instructions will enter the model request")
	}
}

func TestWorkspaceAccountBindsPreviewedRuntime(t *testing.T) {
	root := loginFixture(t, map[string]string{"claude": `printf '%s\n' '{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"team"}'`})
	rt := devconfig.ProviderRuntime{Path: filepath.Join(root, "claude"), Version: "2.1.352"}
	_, first := WorkspaceAccount(t.Context(), Claude, rt)
	rt.Version = "2.1.353"
	_, next := WorkspaceAccount(t.Context(), Claude, rt)
	if first == "" || next == "" || first == next {
		t.Fatal("account generation must track the previewed CLI version")
	}
}

func TestWorkspaceAccountSurvivesTokenRefresh(t *testing.T) {
	root := loginFixture(t, map[string]string{"claude": `printf '%s\n' '{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"team"}'`})
	profile := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
	rt := devconfig.ProviderRuntime{Path: filepath.Join(root, "claude"), Version: "2.1.352"}
	generation := func(file, contents string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(profile, file), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		_, got := WorkspaceAccount(t.Context(), Claude, rt)
		if got == "" {
			t.Fatal("verified subscription was not recognized")
		}
		return got
	}
	first := generation(".credentials.json", "synthetic")
	if generation(".credentials.json", "synthetic refreshed") != first {
		t.Fatal("a token refresh must not look like an account change")
	}
	if generation("settings.json", `{"env":{}}`) == first {
		t.Fatal("changed settings must be checked again")
	}
}

func TestCodexWorkspaceGenerationTracksTheAccount(t *testing.T) {
	profile := t.TempDir()
	t.Setenv("CODEX_HOME", profile)
	generation := func(auth string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(profile, "auth.json"), []byte(auth), 0o600); err != nil {
			t.Fatal(err)
		}
		return workspaceGeneration(Codex, devconfig.ProviderRuntime{Path: "codex", Version: "1"})
	}
	first := generation(`{"tokens":{"account_id":"one","access_token":"synthetic"}}`)
	if generation(`{"tokens":{"account_id":"one","access_token":"synthetic refreshed"}}`) != first {
		t.Fatal("a token refresh must not look like an account change")
	}
	if generation(`{"tokens":{"account_id":"two","access_token":"synthetic"}}`) == first {
		t.Fatal("another ChatGPT workspace must be checked again")
	}
	if generation(`{"tokens":{}}`) == first {
		t.Fatal("an unknown account must not match a known one")
	}
}

func TestWorkspaceSignedOutClearsIdentity(t *testing.T) {
	root := loginFixture(t, map[string]string{"claude": `printf '%s\n' '{"loggedIn":false}'`})
	if mode, generation := WorkspaceAccount(t.Context(), Claude, devconfig.ProviderRuntime{Path: filepath.Join(root, "claude")}); mode != "signed_out" || generation != "" {
		t.Fatal("signed-out CLI retained an identity")
	}
}

func TestWorkspaceAccountRequiresSubscription(t *testing.T) {
	root := loginFixture(t, map[string]string{"claude": `printf '%s\n' '{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"team"}'`})
	if mode, generation := WorkspaceAccount(t.Context(), Claude, devconfig.ProviderRuntime{Path: filepath.Join(root, "claude")}); mode != AuthSubscription || generation == "" {
		t.Fatal("verified subscription was not recognized")
	}
	museAuth(museTestAuth)(root)
	if mode, generation := WorkspaceAccount(t.Context(), Muse, devconfig.ProviderRuntime{Path: filepath.Join(root, "claude")}); mode != AuthUnknown || generation != "" {
		t.Fatal("inferred Muse billing")
	}
}

func TestClaudeProfileUsesOnlyExplicitConfigOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, dir := range []string{"", filepath.Join(home, "custom")} {
		t.Setenv("CLAUDE_CONFIG_DIR", dir)
		var found string
		for _, env := range nativeProfileEnv(Claude) {
			if value, ok := strings.CutPrefix(env, "CLAUDE_CONFIG_DIR="); ok {
				if value == "" {
					t.Fatal("empty config override")
				}
				found = value
			}
		}
		if found != dir {
			t.Fatalf("config override %q, want %q", found, dir)
		}
	}
}
