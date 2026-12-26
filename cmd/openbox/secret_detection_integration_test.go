package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

func TestSecretDetectionHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	memhttptest.RequireBind(t)
	name := "openbox.test"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := buildHookIntegrationCLI(t, name)
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		for _, capture := range []string{"0", "1"} {
			for _, mode := range []string{"default", "attempted-off", "locked-on", "locked-off", "unsealed", "confirmed"} {
				t.Run(provider+"/capture-"+capture+"/"+mode, func(t *testing.T) {
					replaySecretDetection(t, bin, provider, capture, mode)
				})
			}
		}
	}
}

func replaySecretDetection(t *testing.T, bin, provider, capture, mode string) {
	t.Helper()
	const marker = "fixture-content-canary"
	const callID = "call_secret_write"
	secret := "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	project := filepath.Join(root, "project")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	server := fakecore.NewReal(t, fakecore.Script{})
	other, hits := timelineIntegrationNoEgressServer(t)
	env, _ := timelineIntegrationCloudEnv(t, root, other)
	env = append(env, "OPENBOX_FINOPS=0", "OPENBOX_REALTIME=0",
		"USERPROFILE="+filepath.Join(root, "user-home"), "APPDATA="+filepath.Join(root, "appdata"),
		"LOCALAPPDATA="+filepath.Join(root, "localappdata"), "MUSE_HOME="+filepath.Join(root, "muse-home"))
	if runtime.GOOS == "windows" {
		env = append(env, "SystemRoot="+os.Getenv("SystemRoot"), "TEMP="+root, "TMP="+root)
	}
	// Leave the alternate configuration and environment pointed elsewhere.
	dir := filepath.Join(root, "home", provider)
	disabled := false
	if err := devconfig.WriteConfig(filepath.Join(dir, "dev.json"), devconfig.Update{
		Mode: devconfig.ModeCloud, AgentID: fakecore.AgentID(), BaseURL: server.URL(), BackendURL: server.URL(),
		IdentityMethod: devconfig.IdentityMethodKeycloakWorkload, RealtimeFlush: &disabled, Telemetry: &disabled,
	}); err != nil {
		t.Fatal(err)
	}
	key, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(filepath.Join(dir, ".env"), map[string]string{
		devconfig.EnvAPIKeyDirect: fakecore.APIKey(), devconfig.EnvWorkloadPrivateKey: key,
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{devconfig.EnvAgentID, devconfig.EnvAPIKeyDirect, devconfig.EnvWorkloadPrivateKey} {
		env = timelineIntegrationSetEnv(env, name, "")
	}
	if err := devconfig.WriteConfig(filepath.Join(root, "dev.json"), devconfig.Update{BaseURL: other, BackendURL: other}); err != nil {
		t.Fatal(err)
	}
	env = timelineIntegrationSetEnv(env, devconfig.EnvContentCapture, capture)
	optOut := mode == "confirmed" || mode == "locked-off"
	if mode != "default" {
		env = timelineIntegrationSetEnv(env, devconfig.EnvSecretDetection, "0")
	}
	switch mode {
	case "locked-on", "locked-off":
		managed := filepath.Join(root, "managed.json")
		body, err := json.Marshal(map[string]any{"locked": []string{"secret_detection"}, "secret_detection": !optOut})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(managed, body, 0600); err != nil {
			t.Fatal(err)
		}
		env = timelineIntegrationSetEnv(env, devconfig.EnvManagedConfig, managed)
	case "unsealed", "confirmed":
		path := filepath.Join(dir, "dev.json")
		update := devconfig.Update{SecretDetection: new(bool)}
		if optOut {
			t.Setenv(devconfig.EnvHome, filepath.Join(root, "home"))
			prev := keyStoreFn
			keyStoreFn = testFileStore
			t.Cleanup(func() { keyStoreFn = prev })
			if err := provisionLocal(testFileStore(), testLocalPin()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(approvalsig.SetSigner(storeSigner(testLocalPin().Read)))
			t.Cleanup(weakening.SetStore(nil))
			approvalsigtest.Confirmed(t, false)
			cur, err := devconfig.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			items := devconfig.SealItems(path, cur, update.Apply(cur), []string{devconfig.KeySecretDetection})
			seals, err := weakening.NewPlan(items).Execute("")
			if err != nil {
				t.Fatal(err)
			}
			update.Seals = devconfig.SealsUpdate(path, items, seals)
		}
		if err := devconfig.WriteConfig(path, update); err != nil {
			t.Fatal(err)
		}
	}
	content := marker + " " + secret
	tool := "Write"
	input := map[string]string{"file_path": filepath.Join(project, "config.txt"), "content": content}
	switch provider {
	case "muse":
		tool = "write_file"
	case "codex":
		tool = "apply_patch"
		input = map[string]string{"command": "*** Begin Patch\n*** Add File: config.txt\n+" + content + "\n*** End Patch"}
	}
	for _, hook := range []string{"UserPromptSubmit", "PreToolUse", "PostToolUse"} {
		doc := map[string]any{"hook_event_name": hook, "session_id": "0195c7e4-1111-7000-8000-000000000001", "turn_id": "turn-1", "cwd": project, "permission_mode": "default"}
		if hook == "UserPromptSubmit" {
			doc["prompt"] = content
		} else {
			doc["tool_name"], doc["tool_input"], doc["tool_use_id"] = tool, input, callID
			if hook == "PostToolUse" {
				doc["tool_response"] = content
			}
		}
		payload, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		out := runTimelineIntegrationHook(t, bin, env, provider, timelineIntegrationEvent{hook: hook}, payload)
		if strings.Contains(out, secret) {
			t.Errorf("%s returned raw secret", hook)
		}
		if hook == "PreToolUse" && optOut && capture == "0" && (strings.Contains(out, "OPENBOX_REDACTED") || strings.Contains(out, "needs redaction")) {
			t.Error("opt-out ignored")
		}
		// Capture independently requires local file protection, even with mapper detection disabled.
		if hook == "PreToolUse" && (!optOut || capture == "1") {
			assertSecretWriteResponse(t, provider, out)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("alternate receiver saw %d requests", hits.Load())
	}
	if server.BootstrapHits() != 1 || server.ExchangeHits() != 1 {
		t.Errorf("expected one cold exchange, got %d bootstrap and %d exchange", server.BootstrapHits(), server.ExchangeHits())
	}
	sawRaw := false
	sawRedaction := false
	check := func(where string, raw []byte) {
		sawRedaction = sawRedaction || bytes.Contains(raw, []byte("OPENBOX_REDACTED"))
		sawRaw = sawRaw || bytes.Contains(raw, []byte(secret))
		if (!optOut || capture == "0") && bytes.Contains(raw, []byte(secret)) || capture == "0" && bytes.Contains(raw, []byte(marker)) {
			t.Errorf("sensitive content reached %s", where)
		}
	}
	sawCall := false
	for _, req := range server.Inbox() {
		sawCall = sawCall || req.ToolUseID() == callID
		check(req.EventType(), req.Raw)
	}
	queued := bytes.Join(fakecore.SpoolLines(filepath.Join(root, "spool")), nil)
	check("queue", queued)
	if capture == "1" && optOut && !sawRaw {
		t.Error("explicit opt-out did not reach mapper")
	}
	if capture == "1" && !optOut && !sawRedaction {
		t.Error("missing redacted content")
	}
	if !sawCall || !bytes.Contains(queued, []byte(callID)) {
		t.Errorf("missing evaluation or queued result")
	}
}

func assertSecretWriteResponse(t *testing.T, provider, out string) {
	t.Helper()
	var reply struct {
		Hook struct {
			Permission string            `json:"permissionDecision"`
			Reason     string            `json:"permissionDecisionReason"`
			Input      map[string]string `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	h := reply.Hook
	// Catalyst holds a Codex rewrite because applying it requires granting permission.
	if provider == "codex" {
		if h.Permission != "deny" || h.Input != nil || !strings.Contains(h.Reason, "needs redaction") {
			t.Error("expected a redaction denial without a permission grant")
		}
		return
	}
	if h.Permission != "" || !strings.Contains(h.Input["content"], "OPENBOX_REDACTED") {
		t.Error("expected a redacted write without a permission grant")
	}
}
