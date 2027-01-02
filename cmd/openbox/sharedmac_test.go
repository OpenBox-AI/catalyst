package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
)

func TestSharedMac(t *testing.T) {
	const system = "_mbsetupuser 248\nnobody -2\nroot 0\nGuest 201\n"
	for name, tc := range map[string]struct {
		ids, hidden string
		guest, path string
		err         error
		want        bool
	}{
		"one person":               {ids: system + "dev 501\n"},
		"two people":               {ids: system + "dev 501\nother 502\n", want: true},
		"a hidden administrator":   {ids: system + "dev 501\nitadmin 502\n", hidden: "itadmin 1\n"},
		"accounts cannot be read":  {err: errors.New("no directory"), want: true},
		"the guest account is on":  {ids: system + "dev 501\n", guest: "1\n", want: true},
		"the guest account is off": {ids: system + "dev 501\n", guest: "0\n"},
		"bound to a directory":     {ids: system + "dev 501\n", path: "CSPSearchPath:\n /Local/Default\n /BSD/local\n /Active Directory/CORP/All Domains\n", want: true},
		"local accounts only":      {ids: system + "dev 501\n", path: "CSPSearchPath:\n /Local/Default\n /BSD/local\n"},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(_ context.Context, _ string, args ...string) ([]byte, error) {
				switch args[len(args)-1] {
				case "IsHidden":
					return []byte(tc.hidden), nil
				case "GuestEnabled":
					if tc.guest == "" {
						return nil, errors.New("no such key")
					}
					return []byte(tc.guest), nil
				case "CSPSearchPath":
					return []byte(tc.path), nil
				}
				return []byte(tc.ids), tc.err
			}
			if got := sharedMac(t.Context(), run); got != tc.want {
				t.Errorf("sharedMac = %v, want %v", got, tc.want)
			}
		})
	}
}

// A second account on the Mac ends what an earlier setup sends.
func TestSharedMacStopsContent(t *testing.T) {
	skipUnlessSupervised(t)
	h := newLaneHarness(t)
	t.Setenv("CODEX_HOME", filepath.Join(h.home, ".codex"))
	if err := os.MkdirAll(filepath.Join(h.home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	a, out, _ := testApp(map[string]string{"HOME": h.home})
	setup := func(tool string) laneReport {
		return a.setupLanes(laneRequest{telemetry: true, telemetryAddr: telemetry.DefaultAddr, provider: tool})
	}
	content := func() (on int) {
		env := activation.CurrentEnv(claudeSettingsPath(h.home))
		for _, key := range activation.TelemetryContentKeys {
			if env[key] == "1" {
				on++
			}
		}
		return on
	}
	setup("claude-code")
	setup("codex")
	if content() != 3 || !providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		t.Fatalf("setup on a Mac with one account sends no content:\n%s", out)
	}
	if got := sharedTelemetryContent(h.home); !slices.Equal(got, []string{"claude-code", "codex"}) {
		t.Fatalf("doctor finds content from %q", got)
	}

	sharedMacFn = func() bool { return true }
	t.Cleanup(func() { sharedMacFn = func() bool { return false } })
	out.Reset()
	a.reportSharedMac(h.home)
	if !strings.Contains(out.String(), "claude-code, codex") {
		t.Errorf("doctor did not warn:\n%s", out)
	}
	// The telemetry service does the same for a setup that nobody repeats.
	codexConfig := providers.CodexConfigTOMLPath()
	stopped, err := stopSharedContent(h.home, claudeSettingsPath(h.home), codexConfig)
	if err != nil || !slices.Equal(stopped, []string{"claude-code", "codex"}) || content() != 0 || providers.HasOwnedCodexOtel(codexConfig) {
		t.Fatalf("the service stopped %q (%v), and %d content keys are on", stopped, err, content())
	}
	if env := activation.CurrentEnv(claudeSettingsPath(h.home)); env["OTEL_LOGS_EXPORTER"] != "otlp" {
		t.Errorf("the service removed the rest of the telemetry settings: %v", env)
	}
	if stopped, err := stopSharedContent(h.home, claudeSettingsPath(h.home), codexConfig); err != nil || len(stopped) != 0 {
		t.Errorf("a second run stopped %q (%v)", stopped, err)
	}
	if got := sharedTelemetryContent(h.home); len(got) != 0 {
		t.Errorf("doctor still finds content from %q", got)
	}
	if report := setup("claude-code"); len(report.failed) != 0 || content() != 0 {
		t.Errorf("Claude Code still sends content (failed %q)", report.failed)
	}
	if report := setup("codex"); len(report.failed) != 0 || providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		t.Errorf("Codex telemetry is still connected (failed %q)", report.failed)
	}
	if got := sharedTelemetryContent(h.home); len(got) != 0 {
		t.Errorf("doctor still finds content from %q", got)
	}
	if relayEnableProblem() != sharedMacRelayProblem {
		t.Error("the relay can be turned on")
	}
	if runtime.GOOS == "darwin" {
		if report := a.setupLanes(laneRequest{transport: true, transportAddr: "127.0.0.1:18790", provider: "claude-code"}); slices.Contains(report.installed, "transport") {
			t.Error("setup installed the relay")
		}
	}
}
