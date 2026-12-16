package lms

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestBundledCodexInferenceKeepsNativeAuthWithoutCopying(t *testing.T) {
	home := loginFixture(t, nil)
	exe := filepath.Join(home, "codex")
	script := []byte("#!/bin/sh\nprintf '%s\\n' 'Logged in using ChatGPT' >&2\n")
	if err := os.WriteFile(exe, script, 0o700); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(home, "native-codex")
	t.Setenv("CODEX_HOME", profile)
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "auth.json"), []byte(`{"fixture":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "config.toml"), []byte("cli_auth_credentials_store = \"keyring\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "synthetic-key")
	t.Setenv("CODEX_API_KEY", "synthetic-key")
	work := t.TempDir()
	cmd, err := cliCommandForRuntime(t.Context(), BuiltinPair(Codex), &Operation{}, work, devconfig.ProviderRuntime{Path: exe, Source: devconfig.RuntimeBundled})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cmd.Env, "CODEX_HOME="+profile) ||
		!slices.Contains(cmd.Args, "cli_auth_credentials_store=\"keyring\"") ||
		!slices.Contains(cmd.Args, "--ignore-user-config") ||
		!slices.Contains(cmd.Args, "forced_login_method=\"chatgpt\"") {
		t.Fatal("bundled checker did not retain the isolated native Codex auth backend")
	}
	for _, assignment := range cmd.Env {
		if strings.HasPrefix(assignment, "OPENAI_API_KEY=") || strings.HasPrefix(assignment, "CODEX_API_KEY=") {
			t.Fatal("bundled checker forwarded an ambient API key")
		}
	}
	if _, err := os.Stat(filepath.Join(work, "home", "auth.json")); !os.IsNotExist(err) {
		t.Fatal("bundled checker copied native auth into the temporary profile")
	}
}

func TestBundledCodexFirstSignInUsesDefaultProfile(t *testing.T) {
	home := loginFixture(t, nil)
	t.Setenv("CODEX_HOME", "")
	exe := filepath.Join(home, "codex")
	script := []byte("#!/bin/sh\nif [ \"${CODEX_HOME+x}\" ]; then exit 2; fi\nprintf '%s\\n' 'Not logged in' >&2\nexit 1\n")
	if err := os.WriteFile(exe, script, 0o700); err != nil {
		t.Fatal(err)
	}
	state, _, reason := bundledAuthStatus(t.Context(), Codex, exe)
	if state != SignedOut {
		t.Fatalf("state = %q, reason = %q", state, reason)
	}
}

func TestBundledCodexFileSignInIsIsolatedFromGlobalInstructions(t *testing.T) {
	for _, store := range []string{"default", "file"} {
		t.Run(store, func(t *testing.T) {
			profile := loginFixture(t, nil)
			t.Setenv("CODEX_HOME", profile)
			var config string
			if store == "file" {
				config = "cli_auth_credentials_store = \"file\"\n"
			}
			for name, contents := range map[string]string{
				"auth.json":          "original credentials",
				"auth.lock":          "",
				"config.toml":        config,
				"AGENTS.md":          "global instructions",
				"AGENTS.override.md": "global override",
			} {
				if err := os.WriteFile(filepath.Join(profile, name), []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			exe := filepath.Join(profile, "codex")
			if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s\\n' 'Logged in using ChatGPT' >&2\n"), 0o700); err != nil {
				t.Fatal(err)
			}

			dir := t.TempDir()
			cmd, err := cliCommandForRuntime(t.Context(), BuiltinPair(Codex), &Operation{}, dir,
				devconfig.ProviderRuntime{Path: exe, Source: devconfig.RuntimeBundled})
			if err != nil {
				t.Fatal(err)
			}
			isolated := filepath.Join(dir, "home")
			if !slices.Contains(cmd.Env, "CODEX_HOME="+isolated) || slices.Contains(cmd.Env, "CODEX_HOME="+profile) {
				t.Fatal("inference did not use only the isolated Codex home")
			}
			if !slices.Contains(cmd.Args, `cli_auth_credentials_store="file"`) {
				t.Fatal("inference did not pin the file credential backend")
			}
			for _, name := range []string{"auth.json", "auth.lock"} {
				target, err := os.Readlink(filepath.Join(isolated, name))
				if err != nil || target != filepath.Join(profile, name) {
					t.Fatalf("%s does not reference the native account file: %v", name, err)
				}
			}
			for _, name := range []string{"config.toml", "AGENTS.md", "AGENTS.override.md"} {
				if _, err := os.Lstat(filepath.Join(isolated, name)); !os.IsNotExist(err) {
					t.Fatalf("%s reached the inference home", name)
				}
			}
		})
	}
}
