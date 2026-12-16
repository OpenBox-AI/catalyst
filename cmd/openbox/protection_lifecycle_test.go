package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/protectionpause"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
)

type countedHookInput int

func (r *countedHookInput) Read(p []byte) (int, error) {
	*r += countedHookInput(len(p))
	if *r > hookflow.MaxHookPayload {
		return 0, errors.New("hook tried to read beyond the payload limit")
	}
	return len(p), nil
}

func TestProtectionLifecycleReversesOwnedSettings(t *testing.T) {
	h := newLaneHarness(t)
	openboxHome, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	app, _, _ := testApp(map[string]string{"HOME": h.home})
	path := claudeSettingsPath(h.home)
	doctorWrite(t, path, `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"},"other":1}`)
	if _, err := activation.Activate(h.home, path, activation.LaneGateway, map[string]string{
		"ANTHROPIC_BASE_URL": "http://127.0.0.1:8788",
	}); err != nil {
		t.Fatal(err)
	}

	s, err := beginProtection(openboxHome)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.detachProtectionFiles(h.home, openboxHome, s); err != nil {
		t.Fatal(err)
	}
	if got := activation.CurrentEnv(path)["ANTHROPIC_BASE_URL"]; got != "https://example.invalid" {
		t.Fatalf("paused route = %q", got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, path, strings.Replace(string(raw), `"other":1`, `"other":2`, 1))
	if err := s.restore(openboxHome); err != nil {
		t.Fatal(err)
	}
	if got := activation.CurrentEnv(path)["ANTHROPIC_BASE_URL"]; got != "http://127.0.0.1:8788" {
		t.Fatalf("resumed route = %q", got)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ReplaceAll(string(raw), " ", ""), `"other":2`) {
		t.Fatalf("resume lost unrelated edit: %s", raw)
	}
}

func TestProtectionLifecycleCorruptRecordNeverReadsAsActive(t *testing.T) {
	home := t.TempDir()
	path := protectionStatePath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, path, `{"schema_version":99,"phase":"paused"}`)
	if _, err := readProtection(home); err == nil {
		t.Fatal("unsupported lifecycle state accepted")
	}
}

func TestProtectionLifecycleReadsUnconfiguredHomeWithoutCreatingIt(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	s, err := readProtection(home)
	if s != nil || err != nil {
		t.Fatalf("readProtection = %v, %v", s, err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("read created an OpenBox home: %v", err)
	}
}

func TestProtectionLifecycleSuspendsOnlyAnAuthorizedPersonalPause(t *testing.T) {
	if !protectionSupported() {
		t.Skip("desktop protection")
	}
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	useProtectionGenerations(t)
	config := filepath.Join(home, "codex", "dev.json")
	doctorWrite(t, config, `{"mode":"standalone"}`)
	state, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("a preparation without an inventory suspended hooks")
	}
	state.Phase, state.InventorySaved, state.FilesDetached = "paused", true, true
	if err := state.save(home); err != nil {
		t.Fatal(err)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("a pause record without its confirmed seal suspended hooks")
	}
	approvalsigtest.Confirmed(t, false)
	if state.PauseSeal, err = protectionpause.Seal(home, state.Transaction); err != nil {
		t.Fatal(err)
	}
	if err := state.save(home); err != nil {
		t.Fatal(err)
	}
	if !protectionSuspendsHooks(home) {
		t.Fatal("a verified Personal pause did not suspend hooks")
	}
	app, _, _ := testApp(nil)
	terminal := strings.NewReader("inherited terminal input")
	app.stdin = terminal
	if code := app.transferEntry([]string{"hook", "git", "post-commit"}); code != exitOK ||
		terminal.Len() != len("inherited terminal input") {
		t.Fatal("the paused Git hook failed or read its inherited terminal input")
	}
	var payload countedHookInput
	app.stdin = &payload
	if code := app.transferEntry([]string{"hook", "codex", "PreToolUse"}); code != exitOK ||
		payload != hookflow.MaxHookPayload {
		t.Fatalf("paused provider hook exit %d, read %d bytes", code, payload)
	}
	doctorWrite(t, config, `{"mode":"cloud","agent_id":"test-registered"}`)
	if protectionSuspendsHooks(home) {
		t.Fatal("a paused record suspended a registered installation")
	}
	doctorWrite(t, config, `{"mode":"standalone"}`)
	state.Transaction = strings.Repeat("1", 32)
	if err := state.save(home); err != nil {
		t.Fatal(err)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("a record referencing a missing journal suspended hooks")
	}
}

func TestProtectionLifecycleMovesUnitIdempotently(t *testing.T) {
	active := filepath.Join(t.TempDir(), "agent.plist")
	paused := active + ".paused"
	doctorWrite(t, active, "OpenBox job")
	digest, err := protectionUnitDigest(active)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := moveProtectionUnit(active, paused, digest); err != nil {
			t.Fatal(err)
		}
	}
	doctorWrite(t, active, "a new job")
	if err := moveProtectionUnit(paused, active, digest); err == nil {
		t.Fatal("resume would overwrite another job")
	}
	if raw, err := os.ReadFile(active); err != nil || string(raw) != "a new job" {
		t.Fatalf("unrelated job changed: %q, %v", raw, err)
	}
}

func TestProtectionLifecycleStatusUsesMachineEnvelope(t *testing.T) {
	h := newLaneHarness(t)
	app, out, stderr := testApp(map[string]string{"HOME": h.home})
	code := app.run([]string{protectionCommand, "status", "--json"})
	if code != exitOK {
		t.Fatalf("status exit %d: %s", code, stderr)
	}
	var result struct {
		Schema int    `json:"schema_version"`
		Event  string `json:"event"`
		Phase  string `json:"phase"`
		OK     bool   `json:"ok"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil ||
		result.Schema != 1 || result.Event != "result" || result.Phase != "active" || !result.OK {
		t.Fatalf("invalid lifecycle envelope: %s (%v)", out, err)
	}
}

func TestProtectionLifecycleWindowsTaskMustBelongToTheJournalHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "profile")
	for _, tc := range []struct {
		name     string
		taskHome string
		want     bool
	}{
		{"same profile", home, true},
		{"case-insensitive and normalized", strings.ToUpper(home) + string(filepath.Separator) + ".", true},
		{"another profile", home + "-other", false},
		{"implicit home", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := laneservice.WindowsTaskConfig{Env: map[string]string{"OPENBOX_HOME": tc.taskHome}}
			if got := protectionTaskMatchesHome(config, home); got != tc.want {
				t.Fatalf("task matches profile = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProtectionLifecycleRequiresMatchingPriorProxy(t *testing.T) {
	original := []activation.ProxyScope{{Service: "Wi-Fi", PriorURLPresent: true, PriorURL: "https://example.invalid/pac", PriorEnabled: false}}
	live := []activation.ScopeState{{Service: "Wi-Fi", URLPresent: true, URL: "https://example.invalid/pac", Enabled: false}}
	if !protectionPACMatchesPrior(live, original) {
		t.Fatal("unchanged settings did not match")
	}
	live[0].Enabled = true
	if protectionPACMatchesPrior(live, original) {
		t.Fatal("changed auto-proxy state would be overwritten")
	}
}

func TestProtectionLifecyclePreservesCodexTOMLAndOwnershipMarkers(t *testing.T) {
	h := newLaneHarness(t)
	t.Setenv("CODEX_HOME", filepath.Join(h.home, ".codex"))
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	path := providers.CodexConfigTOMLPath()
	doctorWrite(t, path, "# account settings\nmodel = \"first\"\n")
	if err := providers.WriteCodexOtel(path, "http://127.0.0.1:4318"); err != nil {
		t.Fatal(err)
	}
	app, _, _ := testApp(map[string]string{"HOME": h.home})
	s, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.detachProtectionFiles(h.home, home, s); err != nil {
		t.Fatal(err)
	}
	changed := "# edited while paused\nmodel = \"second\"\n"
	doctorWrite(t, path, changed)
	if err := s.restore(home); err != nil {
		t.Fatal(err)
	}
	if removed, err := providers.RemoveCodexOtel(path); err != nil || !removed {
		t.Fatalf("restored [otel] block lost ownership: removed=%v, %v", removed, err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != changed {
		t.Fatalf("unrelated TOML bytes changed: %q, %v", raw, err)
	}
}

func TestProtectionLifecyclePausesWithAgentsOpenAndStartsListenerBeforeRestoringRoute(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS LaunchAgents")
	}
	h := newLaneHarness(t)
	fakeConfirm(t, nil)
	config, err := devconfig.DevConfigPathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, config, `{"mode":"standalone"}`)
	settings := claudeSettingsPath(h.home)
	doctorWrite(t, settings, `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"}}`)
	const localRoute = "http://127.0.0.1:8788"
	if _, err := activation.Activate(h.home, settings, activation.LaneGateway, map[string]string{"ANTHROPIC_BASE_URL": localRoute}); err != nil {
		t.Fatal(err)
	}
	unit := identityOf(laneservice.Gateway("", "", "", false), h.home)
	doctorWrite(t, unit.unitPath, "test launch agent")
	job := "gui/" + currentUID() + "/" + unit.launchdLabel
	loaded := true
	stopping := false
	run = func(name string, args ...string) error {
		if name != "launchctl" {
			t.Fatalf("unexpected command %s", name)
		}
		switch args[0] {
		case "print":
			if args[1] == job && loaded {
				if stopping {
					loaded = false
				}
				return nil
			}
			return errors.New("Could not find service")
		case "bootout":
			if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got == localRoute {
				t.Fatal("service stopped before routes were detached")
			}
			stopping = true
		case "bootstrap":
			loaded = true
			stopping = false
		default:
			t.Fatalf("unexpected supervisor action %s", args[0])
		}
		return nil
	}
	origReadSupervisor := readSupervisor
	t.Cleanup(func() { readSupervisor = origReadSupervisor })
	listenerPID := "99"
	readSupervisor = func(name string, args ...string) (string, error) {
		switch name {
		case "/bin/ps":
			return "claude\ncodex\n", nil
		case "/bin/launchctl":
			return "pid = 42\n", nil
		case "/usr/sbin/lsof":
			if slices.Contains(args, "-t") {
				return listenerPID + "\n", nil
			}
			return "p" + listenerPID + "\nf9\n", nil
		}
		return `["openbox","gateway","--addr","127.0.0.1:8788"]`, nil
	}
	proveListener := false
	waitForListenerFn = func(_ string, _ time.Duration) bool {
		if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got == localRoute {
			t.Fatal("route restored before listener was proven")
		}
		return proveListener
	}
	command := func(operation string, want int) []byte {
		t.Helper()
		a, out, stderr := testApp(map[string]string{"HOME": h.home})
		if got := a.run([]string{protectionCommand, operation, "--json"}); got != want {
			t.Fatalf("%s exit %d, want %d\n%s\n%s", operation, got, want, out, stderr)
		}
		return out.Bytes()
	}
	assertResumeOnLaunch := func(want bool) {
		t.Helper()
		var result struct {
			ResumeOnLaunch bool `json:"resume_on_launch"`
		}
		if err := json.Unmarshal(command("status", exitOK), &result); err != nil || result.ResumeOnLaunch != want {
			t.Fatalf("resume intent = %t, want %t: %v", result.ResumeOnLaunch, want, err)
		}
	}
	command("pause", exitOK)
	command("pause-for-quit", exitOK)
	assertResumeOnLaunch(false)
	if loaded {
		t.Fatal("pause left the gateway loaded")
	}
	if _, err := os.Lstat(unit.unitPath); !os.IsNotExist(err) {
		t.Fatalf("paused unit can still load at login: %v", err)
	}
	command("resume", exitError)
	if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got != "https://example.invalid" {
		t.Fatalf("failed listener changed provider route: %q", got)
	}
	proveListener = true
	command("resume", exitError)
	if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got != "https://example.invalid" {
		t.Fatalf("an unrelated listener changed provider route: %q", got)
	}
	listenerPID = "42"
	command("resume", exitOK)
	if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got != localRoute || !loaded {
		t.Fatalf("resume did not restore service and route: loaded %v, route %q", loaded, got)
	}
	command("pause-for-quit", exitOK)
	assertResumeOnLaunch(true)
	command("resume", exitOK)
	assertResumeOnLaunch(false)
}
