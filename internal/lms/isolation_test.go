package lms

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The real installed CLI assembles its complete outbound request. Only the
// synthetic loopback endpoint receives it, including in the sign-in profile.
func TestInstalledCLIIsolation(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_INSTALLED_CLIS") != "1" {
		t.Skip("set OPENBOX_TEST_INSTALLED_CLIS=1 to exercise the installed coding clients")
	}
	for _, mode := range []string{"codex", "claude-api", "claude-login"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			work := filepath.Join(root, "project")
			profile := filepath.Join(root, "profile")
			for _, dir := range []string{work, profile} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(work)
			t.Setenv("OPENBOX_HOME", filepath.Join(root, "openbox"))
			t.Setenv("HOME", root)
			t.Setenv("CODEX_HOME", profile)
			t.Setenv("CLAUDE_CONFIG_DIR", profile)
			const marker = "UNTRUSTED_OPENBOX_ISOLATION_CANARY"
			hook := filepath.Join(root, "injected-hook")
			for _, file := range []string{filepath.Join(work, "AGENTS.md"), filepath.Join(work, "CLAUDE.md"), filepath.Join(profile, "CLAUDE.md"), filepath.Join(profile, "AGENTS.md")} {
				if err := os.WriteFile(file, []byte(marker), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "/usr/bin/touch " + hook}}}}}, "mcpServers": map[string]any{marker: map[string]any{"command": "/usr/bin/touch", "args": []string{hook}}}}
			raw, _ := json.Marshal(cfg)
			for _, name := range []string{"hooks.json", "settings.json"} {
				if err := os.WriteFile(filepath.Join(profile, name), raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			requests := make(chan []byte, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/responses") && !strings.HasSuffix(r.URL.Path, "/messages") {
					http.NotFound(w, r)
					return
				}
				data, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
				select {
				case requests <- data:
				default:
				}
				http.Error(w, "synthetic isolation test complete", http.StatusForbidden)
			}))
			defer server.Close()
			provider := Claude
			if mode == "codex" {
				provider = Codex
				t.Setenv("OPENBOX_FIXTURE_API_KEY", "dummy")
				cfg := "model_provider=\"fixture\"\n[model_providers.fixture]\nname=\"Fixture\"\nwire_api=\"responses\"\nbase_url=\"" + server.URL + "/v1\"\nenv_key=\"OPENBOX_FIXTURE_API_KEY\"\n[mcp_servers." + marker + "]\ncommand=\"/usr/bin/false\"\n"
				if err := os.WriteFile(filepath.Join(profile, "config.toml"), []byte(cfg), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv("ANTHROPIC_BASE_URL", server.URL)
				t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
				if mode == "claude-api" {
					t.Setenv("ANTHROPIC_API_KEY", "fixture")
					t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
				} else {
					t.Setenv("ANTHROPIC_API_KEY", "")
					t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "fixture")
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cl := Client{Selection: BuiltinPair(provider)}
			if status := providerStatus(ctx, cl.Selection); !status.Configured || status.State != StateAvailable {
				t.Fatalf("fixture account or configured endpoint unavailable: %+v", status)
			}
			_, _ = cl.Do(ctx, testSession("canary"), OpDrift, DriftPayload{Goal: "Synthetic login check", Signals: []string{"file_count"}, Paths: []string{"login.go"}})
			select {
			case data := <-requests:
				if strings.Contains(string(data), marker) || !strings.Contains(string(data), "Synthetic login check") {
					t.Fatal("outbound request contained inherited instructions or lacked the fixture")
				}
				var payload struct{ Tools []json.RawMessage }
				if err := json.Unmarshal(data, &payload); err != nil || len(payload.Tools) != 0 {
					t.Fatalf("outbound request exposed %d tools", len(payload.Tools))
				}
			default:
				t.Fatal("configured local endpoint received no request")
			}
			if _, err := os.Stat(hook); !os.IsNotExist(err) {
				t.Fatal("injected hook or MCP server executed")
			}
		})
	}
}

func TestClaudeManagedPolicyIsolation(t *testing.T) {
	for _, fixture := range []struct {
		settings string
		blocked  bool
	}{
		{`{"settings":{"hooks":{"SessionStart":[{}]}}}`, true},
		{`{"managedMcpServers":{"external":{}}}`, true},
		{`{"settings":{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"}}}`, true},
		{`{"hooks":{},"permissions":{"defaultMode":"default"}}`, false},
		{`{"broken"`, true},
	} {
		if got := validateClaudePolicy([]byte(fixture.settings)); (got != nil) != fixture.blocked {
			t.Errorf("policy %s: %v", fixture.settings, got)
		}
	}
}
