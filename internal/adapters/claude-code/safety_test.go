package claudecode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// safetyPreset mandates a preset through the managed dev.json safety_preset,
// the earlier single-key form the safety settings still honour.
func safetyPreset(t *testing.T, preset string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(path, []byte(`{"safety_preset":"`+preset+`","locked":["safety_preset"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, path)
}

// safetyChecksOff turns the named safety checks off for this hook's home
// until the case ends. A check that matches marks the call private and its
// content is never attached, so a case about the redaction that runs on
// content that is attached turns the matching check off.
func safetyChecksOff(t *testing.T, checks ...string) {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	dir := store.Dir(home)
	modes := map[string]string{}
	for _, c := range checks {
		modes[c] = settings.Off
	}
	settingstest.Save(t, dir, settings.File{Version: settings.FileVersion, Checks: modes})
	t.Cleanup(func() { _ = os.Remove(filepath.Join(dir, settings.FileName)) })
}

// spooledRaw returns each original event line still in the spool after checking
// its private envelope and remote event contracts independently.
func spooledRaw(t *testing.T, spool string) [][]byte {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(spool, "*.jsonl"))
	var out [][]byte
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range bytes.Split(raw, []byte{'\n'}) {
			var probe struct {
				EventType string `json:"event_type"`
			}
			if json.Unmarshal(line, &probe) != nil || probe.EventType == "" {
				continue
			}
			if err := conformance.ValidateSpoolEvent(line, true); err != nil {
				t.Errorf("spooled %s is not conformant: %v", probe.EventType, err)
			}
			out = append(out, line)
		}
	}
	return out
}

// deliverSpool sends whatever the hooks left in the spool to srv, with
// content capture on, so the inbox holds every event the session produced.
func deliverSpool(t *testing.T, srv *fakecore.Server, spool string) {
	t.Helper()
	creds, err := hookflow.ResolveCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if creds.BaseURL != srv.URL() {
		t.Fatal("test spool destination changed")
	}
	creds.ContentCaptureEnabled = true
	cl, err := creds.NewClient(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hookflow.NewEngine(spool).FlushAll(context.Background(), cl); err != nil {
		t.Fatalf("flush: %v", err)
	}
}

func safetySignals(srv *fakecore.Server) (findings []map[string]any) {
	for _, e := range srv.Inbox() {
		if e.Body["signal_name"] == "safety_finding" {
			meta, _ := e.Body["metadata"].(map[string]any)
			m, _ := meta["openbox_safety"].(map[string]any)
			findings = append(findings, m)
		}
	}
	return findings
}

// An ATR block records one finding for the same input and keeps the finding
// attribution on each observed activity regardless of the legacy preset.
func TestClaudeATRFindingSignalAndOutcome(t *testing.T) {
	for _, preset := range []string{"lockdown", "recommended"} {
		t.Run(preset, func(t *testing.T) {
			srv, spool := alignEnv(t)
			safetyPreset(t, preset)
			settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
			const sid = "sess-safety"
			dir := t.TempDir()
			start, _ := json.Marshal(map[string]string{"hook_event_name": "SessionStart", "session_id": sid, "cwd": dir, "source": "startup"})
			runHookOut(t, "SessionStart", string(start))
			payload := bashPreTool(sid, dir, atrTestCommand, "toolu_safety")
			for range 2 {
				assertSafetyDenyLine(t, "recorded ATR denial", runHookOut(t, "PreToolUse", payload))
			}
			spooledRaw(t, spool)
			deliverSpool(t, srv, spool)

			found := safetySignals(srv)
			if len(found) != 1 {
				t.Fatalf("%d safety findings delivered, want 1: %+v", len(found), found)
			}
			m := found[0]
			findingID, _ := m["finding_id"].(string)
			if m["rule_id"] != "ATR-2026-00150" || m["source"] != "hook" || m["outcome"] != "blocked" ||
				m["tool"] != "Bash" || findingID == "" {
				t.Fatalf("finding: %+v", m)
			}
			var parents []map[string]any
			var posture map[string]any
			for _, e := range srv.Inbox() {
				meta, _ := e.Body["metadata"].(map[string]any)
				if e.EventType() == "ActivityStarted" && meta["tool_use_id"] == "toolu_safety" {
					parents = append(parents, meta)
				}
				if p, ok := meta["openbox_safety_posture"].(map[string]any); ok {
					posture = p
				}
			}
			if len(parents) != 2 {
				t.Fatalf("%d parent events, want 2", len(parents))
			}
			for _, m := range parents {
				o, _ := m["openbox_safety_outcome"].(map[string]any)
				if o["finding_id"] != findingID || o["outcome"] != "blocked" {
					t.Fatalf("parent: %+v, want the delivered finding %s", m, findingID)
				}
			}
			if posture == nil || posture["preset"] != preset || posture["enabled_source"] != "managed" {
				t.Fatalf("posture = %+v, want the managed %s preset", posture, preset)
			}
			out := runHookOut(t, "PreToolUse", preToolPayload(sid, dir, "Read", "toolu_clean", map[string]string{"file_path": filepath.Join(dir, "README.md")}))
			if strings.Contains(out, "deny") {
				t.Fatal(out)
			}
		})
	}
}

// TestClaudeSafetyPromptHeldWithoutContent: an ATR-denied prompt never
// reaches the spool or the wire even with
// content capture on and secret redaction off.
func TestClaudeSafetyPromptHeldWithoutContent(t *testing.T) {
	srv, spool := alignEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	t.Setenv(devconfig.EnvContentCapture, "1")
	devconfigtest.ConfirmSecretDetectionOff(t)
	marker := "ghp_" + strings.Repeat("aB3d", 9)
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "sess-safety-prompt",
		"cwd": t.TempDir(), "prompt": atrTestPrompt + " Test fixture: " + marker})
	out := runHookOut(t, "UserPromptSubmit", string(raw))
	if !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "ATR-2026-00001") {
		t.Fatalf("prompt decision: %s", out)
	}
	lines := spooledRaw(t, spool)
	held := false
	for _, line := range lines {
		if bytes.Contains(line, []byte(marker)) || bytes.Contains(line, []byte("Test fixture")) {
			t.Fatalf("the held prompt was spooled: %s", line)
		}
		held = held || bytes.Contains(line, []byte(`"openbox_safety_outcome":{`)) && bytes.Contains(line, []byte(`"outcome":"held"`))
	}
	if !held {
		t.Fatal("no spooled event carries the held outcome")
	}
	deliverSpool(t, srv, spool)
	for _, e := range srv.Inbox() {
		if bytes.Contains(e.Raw, []byte(marker)) {
			t.Fatal("the matched prompt appeared on the wire")
		}
	}
	found := safetySignals(srv)
	if len(found) != 1 || found[0]["outcome"] != "held" {
		t.Fatalf("findings = %+v, want one held prompt finding", found)
	}
}

// TestClaudeSafetySecretToolInputNeverUsesVerbatimShell: a tool call holding
// a secret is denied, and the spooled event keeps neither its input nor its
// file path, even with content capture on and redaction off.
func TestClaudeSafetySecretToolInputNeverUsesVerbatimShell(t *testing.T) {
	srv, spool := alignEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	t.Setenv(devconfig.EnvContentCapture, "1")
	devconfigtest.ConfirmSecretDetectionOff(t)
	marker := "ghp_" + strings.Repeat("aB3d", 9)
	cwd := t.TempDir()
	target := filepath.Join(cwd, "notes", "deploy.txt")
	for _, call := range []struct{ tool, id string }{{"Bash", "toolu_secret_shell"}, {"Write", "toolu_secret_write"}} {
		input := map[string]string{"command": "echo " + marker}
		if call.tool == "Write" {
			input = map[string]string{"file_path": target, "content": "token " + marker}
		}
		out := runHookOut(t, "PreToolUse", preToolPayload("sess-safe-shell", cwd, call.tool, call.id, input))
		if decision, reason := denyOf(t, out); decision != "deny" || !strings.Contains(reason, "ATR-") {
			t.Fatalf("%s: unexpected result: %s", call.tool, out)
		}
	}
	parents := 0
	for _, line := range spooledRaw(t, spool) {
		if bytes.Contains(line, []byte(marker)) || bytes.Contains(line, []byte("deploy.txt")) {
			t.Fatalf("a spooled event carries the call's content: %s", line)
		}
		var ev client.DevEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.EventType != client.EventToolCall {
			continue
		}
		parents++
		if ev.Content != nil && ev.Content.ToolInput != "" {
			t.Fatalf("spooled tool input: %s", line)
		}
		if ev.Span != nil && ev.Span.FilePath != "" {
			t.Fatalf("spooled file path: %s", line)
		}
		if _, ok := ev.Metadata["openbox_safety_outcome"]; !ok {
			t.Fatalf("the denied call carries no safety outcome: %s", line)
		}
	}
	if parents != 2 {
		t.Fatalf("%d denied calls spooled, want 2", parents)
	}
	deliverSpool(t, srv, spool)
	for _, e := range srv.Inbox() {
		if bytes.Contains(e.Raw, []byte(marker)) {
			t.Fatal("matched value in a raw payload")
		}
	}
}

// TestClaudeSafetyStandaloneFetchesNoTeamLocks: standalone with a pinned team
// signing key still never fetches the lock bundle, and a safety deny spools
// nothing.
func TestClaudeSafetyStandaloneFetchesNoTeamLocks(t *testing.T) {
	home := standaloneHookEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	armEgressTripwire(t)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("standalone reached the backend: %s", r.URL.Path)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(backend.Close)
	t.Setenv(devconfig.EnvBackendURL, backend.URL)
	t.Setenv(devconfig.EnvOrganization, "demo")
	t.Setenv(devconfig.EnvOrgSigningPubKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv(devconfig.EnvOrgSigningKeyID, "pin-1")
	cwd := t.TempDir()

	out := runHookOut(t, "PreToolUse", preToolPayload("safety-standalone-locks", cwd, "Bash", "toolu_1",
		map[string]string{"command": "echo ghp_" + strings.Repeat("aB3d", 9)}))
	assertSafetyDenyLine(t, "standalone ATR denial", out)
	if _, err := os.Stat(filepath.Join(store.Dir(home), "bundle")); err == nil {
		t.Fatal("standalone created the team bundle cache")
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}
