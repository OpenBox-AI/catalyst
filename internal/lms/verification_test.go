//go:build darwin || linux

package lms

import (
	"os"
	"path/filepath"
	"testing"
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
