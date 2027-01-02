package main

import (
	"bytes"
	"context"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func configRun(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	a, out, errb := testApp(nil)
	a.stdin = strings.NewReader(stdin)
	code := a.run(append([]string{"config"}, args...))
	return code, out.String(), errb.String()
}

func configValueOf(t *testing.T, doc map[string]any, provider, key string) map[string]any {
	t.Helper()
	for _, raw := range doc["values"].([]any) {
		v := raw.(map[string]any)
		if v["key"] == key && (provider == "" || v["provider"] == provider) {
			return v
		}
	}
	t.Fatalf("no value for %s/%s in %v", provider, key, doc)
	return nil
}

func TestConfigSchema(t *testing.T) {
	code, out, errb := configRun(t, "", "schema", "--json")
	if code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	requireMachineLines(t, out)
	todayGolden(t, "../testdata/config/schema.json.golden", out)
	for _, inert := range []string{`"enforce"`, `"fail_closed"`, `"tier2"`, `"require_verified_bundle"`} {
		if strings.Contains(out, `"key":`+inert) {
			t.Errorf("schema offers the inert setting %s", inert)
		}
	}
}

func TestConfigGetSourcesAndReadOnly(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	os.Unsetenv(devconfig.EnvFindings)

	// default only
	code, out, errb := configRun(t, "", "get", "--json", "--provider", "claude-code")
	if code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	doc := requireMachineLines(t, out)[0]
	if doc["env_visibility"] != "app_only" {
		t.Errorf("env_visibility = %v", doc["env_visibility"])
	}
	if v := configValueOf(t, doc, "claude-code", "findings"); v["source"] != "default" || v["read_only"] != false {
		t.Fatalf("findings = %v", v)
	}
	if v := configValueOf(t, doc, "claude-code", "mode"); v["value"] != "standalone" || v["read_only"] != true {
		t.Fatalf("mode = %v", v)
	}

	// file set
	if code, _, errb := configRun(t, `{"provider":"claude-code","changes":{"findings":true}}`, "set", "--json"); code != exitOK {
		t.Fatalf("set: %s", errb)
	}
	_, out, _ = configRun(t, "", "get", "--json", "--provider", "claude-code")
	if v := configValueOf(t, requireMachineLines(t, out)[0], "claude-code", "findings"); v["source"] != "user" || v["value"] != true {
		t.Fatalf("findings after set = %v", v)
	}

	// env override
	t.Setenv(devconfig.EnvFindings, "false")
	_, out, _ = configRun(t, "", "get", "--json", "--provider", "claude-code")
	if v := configValueOf(t, requireMachineLines(t, out)[0], "claude-code", "findings"); v["source"] != "env" || v["read_only"] != true || v["value"] != false {
		t.Fatalf("findings under env = %v", v)
	}

	// managed safety
	managed := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(managed, []byte(`{"safety":{"preset":"lockdown","locked":["preset"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, managed)
	_, out, _ = configRun(t, "", "get", "--json", "--provider", "claude-code")
	if v := configValueOf(t, requireMachineLines(t, out)[0], "", "safety.preset"); v["value"] != "lockdown" || v["read_only"] != true || v["source"] != "managed" {
		t.Fatalf("safety.preset under a managed lock = %v", v)
	}

	// managed mode lock: the locked mode is reported over dev.json's, as managed
	modeLock := filepath.Join(t.TempDir(), "managed-mode.json")
	if err := os.WriteFile(modeLock, []byte(`{"mode":"cloud","locked":["mode"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, modeLock)
	_, out, _ = configRun(t, "", "get", "--json", "--provider", "claude-code")
	if v := configValueOf(t, requireMachineLines(t, out)[0], "claude-code", "mode"); v["value"] != "cloud" || v["read_only"] != true || v["source"] != "managed" || v["reason"] != modeLock {
		t.Fatalf("mode under a managed lock = %v", v)
	}
}

// A standalone dev.json as init writes it (mode, agent id, telemetry on, no
// local_constraints key) reads as Warn for every tool, with checks on and the
// activity feed on; an explicit Block in the file still reads as Block.
func TestConfigGetStandaloneGoalActionDefaultsToWarn(t *testing.T) {
	for _, variant := range []struct {
		name, extra, wantAction, wantSource, wantTelemetrySource string
	}{
		{"default", `,"telemetry":true`, "notify", "default", "user"},
		// No telemetry key at all: the default is still on, from the default.
		{"no telemetry key", ``, "notify", "default", "default"},
		{"explicit block", `,"telemetry":true,"local_constraints":{"enabled":true,"action":"block"}`, "block", "user", "user"},
	} {
		for _, tool := range []string{"claude-code", "codex", "muse"} {
			name := tool + "/" + variant.name
			body := `{"mode":"standalone","agent_id":"agent-` + tool + `"` + variant.extra + `}`
			wantAction, wantSource := variant.wantAction, variant.wantSource
			t.Run(name, func(t *testing.T) {
				isolateStandaloneHome(t)
				for _, env := range []string{devconfig.EnvLocalConstraints, "OPENBOX_TELEMETRY"} {
					t.Setenv(env, "")
					os.Unsetenv(env)
				}
				p, err := devconfig.DevConfigPathFor(tool)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				code, out, errb := configRun(t, "", "get", "--json", "--provider", tool)
				if code != exitOK {
					t.Fatalf("exit = %d; stderr=%s", code, errb)
				}
				doc := requireMachineLines(t, out)[0]
				if v := configValueOf(t, doc, tool, "local_constraints.action"); v["value"] != wantAction || v["source"] != wantSource {
					t.Fatalf("local_constraints.action = %v, want %s from %s", v, wantAction, wantSource)
				}
				if v := configValueOf(t, doc, tool, "local_constraints.enabled"); v["value"] != true {
					t.Fatalf("local_constraints.enabled = %v", v)
				}
				if v := configValueOf(t, doc, tool, "telemetry"); v["value"] != true || v["source"] != variant.wantTelemetrySource {
					t.Fatalf("telemetry = %v, want true from %s", v, variant.wantTelemetrySource)
				}
				if v := configValueOf(t, doc, tool, "mode"); v["value"] != "standalone" {
					t.Fatalf("mode = %v", v)
				}
			})
		}
	}
}

func toolDevJSON(t *testing.T, tool string) []byte {
	t.Helper()
	p, err := devconfig.DevConfigPathFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestConfigSetChangesOnlyWhatItNames(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	os.Unsetenv(devconfig.EnvFindings)
	if code, _, errb := configRun(t, `{"provider":"claude-code","changes":{"findings":true}}`, "set", "--json"); code != exitOK {
		t.Fatalf("seed: %s", errb)
	}
	code, out, errb := configRun(t, `{"provider":"claude-code","changes":{"content_capture":false}}`, "set", "--json")
	if code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	res := terminalEvent(t, requireMachineLines(t, out))
	changes := res["changes"].([]any)
	if res["ok"] != true || len(changes) != 1 || changes[0].(map[string]any)["applies"] != "immediate" {
		t.Fatalf("result = %v", res)
	}
	cfg, err := devconfig.Load(mustDevPath(t, "claude-code"))
	if err != nil || cfg.ContentCapture == nil || *cfg.ContentCapture || cfg.Findings == nil || !*cfg.Findings {
		t.Fatalf("cfg = %+v (%v)", cfg, err)
	}
}

// Turning capture off can stop an organization's policies, so it says so.
// A Personal install has no such policies.
func TestConfigSetWarnsWhenCaptureOffBlindsPolicies(t *testing.T) {
	const off = `{"provider":"claude-code","changes":{"content_capture":false}}`
	runStandaloneInit(t, "claude-code")
	if code, _, errb := configRun(t, off, "set", "--json"); code != exitOK || strings.Contains(errb, captureOffWarning) {
		t.Errorf("personal: exit = %d; stderr=%s", code, errb)
	}
	isolateHomeOnly(t)
	cloudInstall(t, "claude-code")
	if code, _, errb := configRun(t, off, "set", "--json"); code != exitOK || !strings.Contains(errb, captureOffWarning) {
		t.Errorf("organization: exit = %d; stderr=%s", code, errb)
	}
}

func TestConfigSetMultiplayerForCodex(t *testing.T) {
	runStandaloneInit(t, "codex")
	t.Setenv(devconfig.EnvMultiplayer, "")
	os.Unsetenv(devconfig.EnvMultiplayer)
	for _, tc := range []struct {
		request string
		want    bool
	}{
		{`{"provider":"codex","changes":{"multiplayer":false}}`, false},
		{`{"provider":"codex","changes":{"multiplayer":true}}`, true},
	} {
		code, out, errb := configRun(t, tc.request, "set", "--json")
		if code != exitOK || terminalEvent(t, requireMachineLines(t, out))["ok"] != true {
			t.Fatalf("set multiplayer to %t: exit=%d stderr=%s", tc.want, code, errb)
		}
		code, out, errb = configRun(t, "", "get", "--json")
		if code != exitOK {
			t.Fatalf("get: exit=%d stderr=%s", code, errb)
		}
		v := configValueOf(t, requireMachineLines(t, out)[0], "codex", "multiplayer")
		if v["value"] != tc.want || v["source"] != "user" {
			t.Fatalf("multiplayer = %v, want explicit %t", v, tc.want)
		}
	}
}

func mustDevPath(t *testing.T, tool string) string {
	t.Helper()
	p, err := devconfig.DevConfigPathFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConfigSetRefusesWithoutWriting(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	before := toolDevJSON(t, "claude-code")
	for name, body := range map[string]string{
		"read-only":     `{"provider":"claude-code","changes":{"mode":"cloud"}}`,
		"unknown":       `{"provider":"claude-code","changes":{"enforce":false}}`,
		"invalid":       `{"provider":"claude-code","changes":{"local_constraints.action":"explode"}}`,
		"mixed":         `{"provider":"claude-code","changes":{"findings":true,"backend_url":"https://x"}}`,
		"no provider":   `{"changes":{"findings":true}}`,
		"wrong type":    `{"provider":"claude-code","changes":{"findings":"yes"}}`,
		"unknown field": `{"provider":"claude-code","changes":{"findings":true},"force":true}`,
	} {
		code, out, _ := configRun(t, body, "set", "--json")
		if code == exitOK {
			t.Errorf("%s: accepted", name)
			continue
		}
		if res := terminalEvent(t, requireMachineLines(t, out)); res["event"] != "error" {
			t.Errorf("%s: terminal = %v", name, res)
		}
	}
	t.Setenv(devconfig.EnvFindings, "true")
	if code, out, _ := configRun(t, `{"provider":"claude-code","changes":{"findings":false}}`, "set", "--json"); code == exitOK ||
		!strings.Contains(out, devconfig.EnvFindings) {
		t.Errorf("an env-overridden change was accepted: %s", out)
	}
	if !bytes.Equal(before, toolDevJSON(t, "claude-code")) {
		t.Fatal("a refused change wrote dev.json")
	}
}

func TestConfigSetLocalConstraintsActionKeepsEnabledFalse(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	if code, _, errb := configRun(t, `{"provider":"claude-code","changes":{"local_constraints.enabled":false}}`, "set", "--json"); code != exitOK {
		t.Fatalf("disable: %s", errb)
	}
	if code, _, errb := configRun(t, `{"provider":"claude-code","changes":{"local_constraints.action":"block"}}`, "set", "--json"); code != exitOK {
		t.Fatalf("action: %s", errb)
	}
	cfg, err := devconfig.Load(mustDevPath(t, "claude-code"))
	if err != nil || cfg.LocalConstraints == nil || cfg.LocalConstraints.Enabled == nil || *cfg.LocalConstraints.Enabled ||
		cfg.LocalConstraints.Action != "block" {
		t.Fatalf("local_constraints = %+v (%v)", cfg.LocalConstraints, err)
	}
}

func TestConfigSetRefusesACorruptConfig(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	path := mustDevPath(t, "claude-code")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := configRun(t, `{"provider":"claude-code","changes":{"findings":true}}`, "set", "--json")
	if code == exitOK {
		t.Fatal("a corrupt config was overwritten")
	}
	if res := terminalEvent(t, requireMachineLines(t, out)); res["code"] != "invalid_config" {
		t.Fatalf("terminal = %v", res)
	}
	if got, _ := os.ReadFile(path); string(got) != "{not json" {
		t.Fatalf("dev.json = %q", got)
	}
}

func TestConfigSetConcurrentChangesBothLand(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	var wg sync.WaitGroup
	for _, body := range []string{
		`{"provider":"claude-code","changes":{"findings":true}}`,
		`{"provider":"claude-code","changes":{"content_capture":false}}`,
		`{"provider":"claude-code","changes":{"secret_detection":false}}`,
		`{"provider":"claude-code","changes":{"approval_hold_ms":5000}}`,
	} {
		wg.Add(1)
		go func(body string) {
			defer wg.Done()
			if code, _, errb := configRun(t, body, "set", "--json"); code != exitOK {
				t.Errorf("%s: %s", body, errb)
			}
		}(body)
	}
	wg.Wait()
	cfg, err := devconfig.Load(mustDevPath(t, "claude-code"))
	if err != nil || cfg.Findings == nil || !*cfg.Findings || cfg.ContentCapture == nil || *cfg.ContentCapture ||
		cfg.SecretDetection == nil || *cfg.SecretDetection || cfg.ApprovalHoldMS != 5000 {
		t.Fatalf("a concurrent change was lost: %+v (%v)", cfg, err)
	}
}

func TestConfigSetUnifiedAutonomousJudging(t *testing.T) {
	home := isolateHome(t)
	dir := filepath.Join(home, "safety")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := []byte(`{"version":1,"preset":"lockdown","checks":{"dangerous_commands":"enforce"}}`)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	expect := func(want bool, source string) {
		t.Helper()
		code, out, errb := configRun(t, "", "get", "--json")
		if code != exitOK {
			t.Fatalf("config get: exit=%d stderr=%s", code, errb)
		}
		if v := configValueOf(t, requireMachineLines(t, out)[0], "", devconfig.KeyAutonomousJudging); v["value"] != want || v["source"] != source {
			t.Fatalf("setting = %v, want value %t from %s", v, want, source)
		}
	}
	expect(false, "default")
	if code, _, errb := configRun(t, `{"changes":{"local_constraints.autonomous_judging":true}}`, "set", "--json"); code != exitOK {
		t.Fatalf("enable: exit=%d stderr=%s", code, errb)
	}
	expect(true, "user")
	if code, _, errb := configRun(t, `{"changes":{"local_constraints.autonomous_judging":false}}`, "set", "--json"); code != exitOK {
		t.Fatalf("disable: exit=%d stderr=%s", code, errb)
	}
	expect(false, "user")
	_, out, _ := configRun(t, "", "get", "--json")
	if strings.Contains(out, `"key":"safety.checks.dangerous_commands"`) || strings.Contains(out, `"key":"safety.agent_decides_ask"`) {
		t.Fatalf("a retired detector appears in the active settings: %s", out)
	}
	f, err := settings.Load(dir)
	if err != nil || f.Checks["dangerous_commands"] != "enforce" {
		t.Fatalf("changing autonomous judging rewrote historical settings: %+v %v", f, err)
	}
}

func TestConfigSetSafetyAndCodexRetrust(t *testing.T) {
	_, _ = runStandaloneInit(t, "codex")
	code, out, errb := configRun(t, `{"provider":"codex","changes":{"safety.preset":"lockdown","findings":false}}`, "set", "--json")
	if code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	res := terminalEvent(t, requireMachineLines(t, out))
	for _, raw := range res["changes"].([]any) {
		c := raw.(map[string]any)
		if c["key"] == "findings" && (c["codex_retrust"] != false || c["applies"] != "immediate") {
			t.Errorf("findings for codex: %v", c)
		}
		if c["key"] == "safety.preset" && c["codex_retrust"] != false {
			t.Errorf("safety.preset: %v", c)
		}
	}
	_, out, _ = configRun(t, "", "get", "--json", "--provider", "codex")
	if v := configValueOf(t, requireMachineLines(t, out)[0], "", "safety.preset"); v["value"] != "lockdown" || v["source"] != "user" {
		t.Fatalf("safety.preset = %v", v)
	}
}

// A check changed in the same request as the preset survives it, although
// setting a preset clears per-check overrides and sorts after the checks.
func TestConfigSetPresetKeepsCheckChangedWithIt(t *testing.T) {
	_, _ = runStandaloneInit(t, "codex")
	body := `{"changes":{"safety.checks.secret_in_tool_result":"enforce","safety.preset":"lockdown"}}`
	if code, _, errb := configRun(t, body, "set", "--json"); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	_, out, _ := configRun(t, "", "get", "--json")
	line := requireMachineLines(t, out)[0]
	if v := configValueOf(t, line, "", "safety.preset"); v["value"] != "lockdown" {
		t.Fatalf("safety.preset = %v", v)
	}
	if v := configValueOf(t, line, "", "safety.checks.secret_in_tool_result"); v["value"] != "enforce" || v["source"] != "user" {
		t.Fatalf("safety.checks.secret_in_tool_result = %v", v)
	}
}

func TestConfigAndStatusPrintUsage(t *testing.T) {
	for _, args := range [][]string{{"config"}, {"config", "--help"}, {"config", "get"}, {"status", "--help"}} {
		a, _, _ := testApp(nil)
		if code := a.run(args); code != exitUsage {
			t.Errorf("%v: exit = %d, want %d", args, code, exitUsage)
		}
	}
}

func TestInferenceConfigValidatesTheMergedPairOfflineAndKeepsAgentsSeparate(t *testing.T) {
	isolateHome(t)
	inferenceCatalog = func(_ context.Context, p string, _ lms.InferenceConfig) []lms.ModelOption {
		pair := lms.BuiltinPair(p)
		return []lms.ModelOption{{Model: pair.Model, Efforts: []string{lms.ModelDefault, pair.Effort}}, {Model: "test-model", Efforts: []string{lms.ModelDefault, "medium"}}}
	}
	set := func(input string, ok bool) {
		t.Helper()
		code, _, errb := configRun(t, input, "set", "--json")
		if (code == exitOK) != ok {
			t.Fatalf("exit %d: %s", code, errb)
		}
	}
	set(`{"provider":"codex","changes":{"inference.model":"test-model"}}`, false)
	set(`{"provider":"codex","changes":{"inference.model":"test-model","inference.effort":"medium"}}`, true)
	set(`{"provider":"codex","changes":{"inference.effort":"high"}}`, false)
	pair := lms.ResolveChecker(t.Context(), lms.Codex)
	if pair.Provider != lms.Codex || pair.Model != "test-model" || pair.Effort != "medium" {
		t.Fatal(pair)
	}
	set(`{"provider":"codex","changes":{"inference.effort":"default"}}`, true)
	if s := lms.ResolveChecker(t.Context(), lms.Codex); s.Effort != lms.ModelDefault {
		t.Fatal(s)
	}
	if s := lms.ResolveChecker(t.Context(), lms.Claude); s != (lms.BuiltinPair(lms.Claude)) {
		t.Fatal(s)
	}
}

func TestRetentionDaysIsAMachineSettingWithoutAProvider(t *testing.T) {
	isolateHome(t)
	code, out, errb := configRun(t, "", "get", "--json")
	if code != exitOK {
		t.Fatalf("get: exit %d: %s", code, errb)
	}
	doc := requireMachineLines(t, out)[0]
	if v := configValueOf(t, doc, "", "retention_days"); v["value"] != float64(devconfig.DefaultRetentionDays) || v["source"] != "default" {
		t.Fatalf("default retention = %v", v)
	}
	if code, _, errb := configRun(t, `{"changes":{"retention_days":30}}`, "set", "--json"); code != exitOK {
		t.Fatalf("set: exit %d: %s", code, errb)
	}
	if got := devconfig.RetentionDays(); got != 30 {
		t.Fatalf("RetentionDays() = %d, want 30", got)
	}
	_, out, _ = configRun(t, "", "get", "--json")
	if v := configValueOf(t, requireMachineLines(t, out)[0], "", "retention_days"); v["value"] != float64(30) || v["source"] != "user" {
		t.Fatalf("saved retention = %v", v)
	}
	for _, bad := range []string{`0`, `3651`, `"7"`, `7.5`} {
		if code, _, _ := configRun(t, `{"changes":{"retention_days":`+bad+`}}`, "set", "--json"); code == exitOK {
			t.Fatalf("retention_days=%s accepted", bad)
		}
	}
	if got := devconfig.RetentionDays(); got != 30 {
		t.Fatalf("a refused change was written: %d", got)
	}
}

func TestDamagedRetentionFileStillLetsConfigGetAndSetRepairIt(t *testing.T) {
	isolateHome(t)
	path, err := devconfig.RetentionPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errb := configRun(t, "", "get", "--json")
	if code != exitOK {
		t.Fatalf("get with a damaged retention file: exit %d: %s", code, errb)
	}
	v := configValueOf(t, requireMachineLines(t, out)[0], "", "retention_days")
	if v["value"] != float64(devconfig.DefaultRetentionDays) || v["source"] != "invalid" || v["reason"] == "" || v["reason"] == nil {
		t.Fatalf("damaged retention = %v", v)
	}
	if code, _, errb := configRun(t, `{"changes":{"retention_days":7}}`, "set", "--json"); code != exitOK {
		t.Fatalf("repair: exit %d: %s", code, errb)
	}
	if _, set, err := devconfig.LoadRetentionDays(); err != nil || !set {
		t.Fatalf("after repair: set=%v err=%v", set, err)
	}
}

func TestConfigSetChecksAvailabilityBeforeWriting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX provider fixture")
	}
	_, _ = runStandaloneInit(t, "codex")
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	if code, _, errb := configRun(t, `{"provider":"codex","changes":{"content_capture":false}}`, "set", "--json"); code != exitOK {
		t.Fatal(errb)
	}
	before := toolDevJSON(t, "codex")
	inferenceCatalog = func(context.Context, string, lms.InferenceConfig) []lms.ModelOption {
		return []lms.ModelOption{{Model: "check-model", Efforts: []string{"medium", lms.ModelDefault}}}
	}
	bin := t.TempDir()
	exe := filepath.Join(bin, "codex")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	const request = `{"provider":"codex","verify_inference":true,"changes":{"inference.model":"check-model","inference.effort":"medium","content_capture":true}}`
	writeHelper(t, exe, "echo 'rate limit' >&2\nexit 1")
	code, out, _ := configRun(t, request, "set", "--json")
	failure := terminalEvent(t, requireMachineLines(t, out))
	if code == exitOK || failure["code"] != "inference_unverified" || !strings.Contains(out, "rate limit") {
		t.Fatalf("failed check = %d %s", code, out)
	}
	cfg, err := lms.LoadInference()
	if err != nil || len(cfg.Agents) != 0 || cfg.Default != (lms.Selection{}) || !bytes.Equal(before, toolDevJSON(t, "codex")) {
		t.Fatalf("failed check applied part of the save: %+v, %v", cfg, err)
	}
	code, out, _ = configRun(t, strings.Replace(request, "medium", "unsupported", 1), "set", "--json")
	if code != exitUsage || !strings.Contains(out, "does not support unsupported reasoning effort") {
		t.Fatalf("unsupported effort = %d %s", code, out)
	}

	// The retry must send the displayed pair and only the fixed check prompt.
	writeHelper(t, exe, `set -eu
case " $* " in *' -m check-model '*) ;; *) exit 1 ;; esac
case " $* " in *' model_reasoning_effort="medium" '*) ;; *) exit 1 ;; esac
[ "$(cat)" = 'Reply with OK.' ]
echo '{"type":"turn.started"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"OK"}}'
echo '{"type":"turn.completed"}'`)
	code, out, _ = configRun(t, request, "set", "--json")
	if code != exitOK || terminalEvent(t, requireMachineLines(t, out))["ok"] != true {
		t.Fatalf("retry = %d %s", code, out)
	}
	cfg, err = lms.LoadInference()
	want := lms.Selection{Provider: lms.Codex, Model: "check-model", Effort: "medium"}
	if err != nil || cfg.Checker(lms.Codex) != want || cfg.Default != (lms.Selection{}) {
		t.Fatalf("saved configuration = %+v, %v", cfg, err)
	}
	if bytes.Equal(before, toolDevJSON(t, "codex")) {
		t.Fatal("successful retry did not apply the other setting")
	}
}

func TestConfigReportsEffectiveDeployment(t *testing.T) {
	home := isolateStandaloneHome(t)
	t.Setenv(devconfig.EnvBaseURL, "https://ci.example/core")
	t.Setenv(devconfig.EnvBackendURL, "https://ci.example/backend")
	t.Setenv(devconfig.EnvAgentID, "")
	if err := devconfig.WriteConfig(filepath.Join(home, "codex", "dev.json"), devconfig.Update{
		AgentID: testAgentIDFor(t, "codex"), BaseURL: "https://stored.example/core/", BackendURL: "https://stored.example/backend/",
	}); err != nil {
		t.Fatal(err)
	}
	a, _, _ := testApp(nil)
	check := func(host, source string) {
		t.Helper()
		values, err := a.toolValues("codex")
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, v := range values {
			if v.Key != "core_url" && v.Key != "backend_url" {
				continue
			}
			seen++
			want := "https://" + host + ".example/" + strings.TrimSuffix(v.Key, "_url")
			if v.Value != want || v.Source != source || !v.ReadOnly {
				t.Errorf("got %+v, want %s from %s", v, want, source)
			}
		}
		if seen != 2 {
			t.Fatalf("got %d endpoint values", seen)
		}
	}
	check("stored", "user")
	t.Setenv(devconfig.EnvAPIKeyDirect, "test-key")
	t.Setenv(devconfig.EnvWorkloadPrivateKey, "test-workload-key")
	t.Setenv(devconfig.EnvAgentID, testAgentIDFor(t, "codex"))
	check("ci", "env")
}

// The organization the saved login is for: unset before `auth`, the saved alias after it, the
// environment's when that overrides it, and invalid (never used) when it breaks the alias rule.
func TestConfigGetOrganization(t *testing.T) {
	for _, c := range []struct {
		name, saved, env string
		want             any
		source, reason   string
	}{
		{name: "not signed in", want: nil, source: "unset"},
		{name: "saved by auth", saved: "acme.dev", want: "acme.dev", source: "user"},
		{name: "environment", saved: "acme.dev", env: "Other", want: "other", source: "env", reason: devconfig.EnvOrganization},
		{name: "invalid", saved: "-bad alias", want: nil, source: "invalid"},
	} {
		t.Run(c.name, func(t *testing.T) {
			isolateStandaloneHome(t)
			t.Setenv(devconfig.EnvOrganization, c.env)
			if c.env == "" {
				os.Unsetenv(devconfig.EnvOrganization)
			}
			tool, err := devconfig.DevConfigPathFor("claude-code")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(tool), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(tool, []byte(`{"mode":"cloud"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.saved != "" {
				org, err := devconfig.DevConfigPathFor("")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(org), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(org, []byte(`{"organization":"`+c.saved+`"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code, out, errb := configRun(t, "", "get", "--json", "--provider", "claude-code")
			if code != exitOK {
				t.Fatalf("exit = %d; stderr=%s", code, errb)
			}
			v := configValueOf(t, requireMachineLines(t, out)[0], "claude-code", "organization")
			if v["value"] != c.want || v["source"] != c.source || v["read_only"] != true {
				t.Fatalf("organization = %v, want %v from %s, read-only", v, c.want, c.source)
			}
			if c.reason != "" && v["reason"] != c.reason {
				t.Fatalf("reason = %v, want %s", v["reason"], c.reason)
			}
		})
	}
	// It is the login's, not a setting: config set refuses it.
	isolateStandaloneHome(t)
	code, _, _ := configRun(t, `{"provider":"claude-code","changes":{"organization":"acme.dev"}}`, "set", "--json")
	if code == exitOK {
		t.Fatal("config set organization succeeded; want it refused as read-only")
	}
}
