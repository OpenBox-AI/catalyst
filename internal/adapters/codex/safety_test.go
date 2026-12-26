package codex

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
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// safetyCloudEnv is a cloud-mode Codex hook against an allowing fake core,
// with no administrator config unless the case sets one.
func safetyCloudEnv(t *testing.T) (*fakecore.Server, string) {
	t.Helper()
	srv, spool := alignEnv(t)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	return srv, spool
}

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

// Repeated ATR denial events refer to the same finding, and session start
// continues to carry the resolved administrator posture. The read is caught
// by a rule whose response actions allow a block.
func TestCodexATRReadSignalAndOutcome(t *testing.T) {
	const rule = "ATR-2026-01608"
	for _, preset := range []string{"lockdown", "recommended"} {
		t.Run(preset, func(t *testing.T) {
			srv, spool := safetyCloudEnv(t)
			safetyPreset(t, preset)
			settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
			const sid = "0195c7e4-4444-7000-8000-000000000001"
			dir := t.TempDir()
			start, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": sid, "cwd": dir,
				"source": "startup", "model": "gpt-5.3-codex", "transcript_path": nil})
			runHook(t, "SessionStart", string(start))
			payload := codexPreTool(sid, dir, "Bash", "call_safety", map[string]string{"command": "cat /etc/shadow"})
			for range 2 {
				out, _ := runHook(t, "PreToolUse", payload)
				decision, reason, _ := parsePreToolUse(t, []byte(out))
				if decision != "deny" || !strings.Contains(reason, rule) {
					t.Fatalf("decision: %s", out)
				}
			}
			spooledRaw(t, spool)
			deliverSpool(t, srv, spool)

			var findingID string
			for _, m := range safetySignals(srv) {
				if m["rule_id"] != rule || m["outcome"] != "blocked" {
					continue
				}
				if findingID != "" || m["source"] != "hook" || m["tool"] != "Bash" {
					t.Fatalf("duplicate or malformed deciding finding: %+v", m)
				}
				findingID, _ = m["finding_id"].(string)
			}
			if findingID == "" {
				t.Fatalf("the deciding ATR finding did not reach Core: %+v", safetySignals(srv))
			}
			var parents []map[string]any
			var posture map[string]any
			for _, e := range srv.Inbox() {
				meta, _ := e.Body["metadata"].(map[string]any)
				if e.EventType() == "ActivityStarted" && meta["tool_use_id"] == "call_safety" {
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
			out, _ := runHook(t, "PreToolUse", codexPreTool(sid, dir, "Bash", "call_clean", map[string]string{"command": "go test ./..."}))
			if strings.Contains(out, "deny") {
				t.Fatal(out)
			}
		})
	}
}

// A credential-shaped value triggers the independent privacy boundary
// even when the ATR prompt check does not stop the turn.
func TestCodexPrivatePromptStaysOffTheWire(t *testing.T) {
	srv, spool := safetyCloudEnv(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	devconfigtest.ConfirmSecretDetectionOff(t)
	marker := atrFixtureCredential()
	const promptPrefix = "private prompt fixture"
	out, _ := runHook(t, "UserPromptSubmit", codexPrompt("0195c7e4-5555-7000-8000-000000000001", promptPrefix+" "+marker))
	if strings.Contains(out, marker) || strings.Contains(out, "allow S-") {
		t.Fatalf("prompt response disclosed a credential or requested an approval: %s", out)
	}
	for _, line := range spooledRaw(t, spool) {
		if bytes.Contains(line, []byte(marker)) || bytes.Contains(line, []byte(promptPrefix)) {
			t.Fatal("the private prompt was spooled")
		}
	}
	deliverSpool(t, srv, spool)
	var submitted bool
	for _, e := range srv.Inbox() {
		if bytes.Contains(e.Raw, []byte(marker)) || bytes.Contains(e.Raw, []byte(promptPrefix)) {
			t.Fatal("the private prompt reached Core")
		}
		submitted = submitted || e.Body["signal_name"] == "prompt_submitted"
	}
	if !submitted {
		t.Fatal("Core received no prompt event")
	}
}

// TestCodexSafetySecretToolInputNeverUsesVerbatimShell: a tool call holding
// a secret is denied, and the spooled event keeps neither its input nor its
// file path, even with content capture on and redaction off.
func TestCodexSafetySecretToolInputNeverUsesVerbatimShell(t *testing.T) {
	srv, spool := safetyCloudEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	t.Setenv(devconfig.EnvContentCapture, "1")
	devconfigtest.ConfirmSecretDetectionOff(t)
	marker := atrFixtureCredential()
	const sid = "0195c7e4-6666-7000-8000-000000000001"
	cwd := t.TempDir()
	// Bash only: the safety checks do not read apply_patch bodies yet, and
	// the Codex mapper puts no file path on a span (the mapper test covers
	// the private patch).
	for _, call := range []struct{ tool, id, command string }{
		{"Bash", "call_secret_shell", "echo " + marker},
		{"Bash", "call_secret_shell_2", "export GITHUB_TOKEN=" + marker},
	} {
		out, _ := runHook(t, "PreToolUse", codexPreTool(sid, cwd, call.tool, call.id, map[string]string{"command": call.command}))
		if decision, reason, _ := parsePreToolUse(t, []byte(out)); decision != "deny" || !strings.Contains(reason, "ATR-") {
			t.Fatalf("%s: unexpected result: %s", call.tool, out)
		}
	}
	parents := 0
	for _, line := range spooledRaw(t, spool) {
		if bytes.Contains(line, []byte(marker)) {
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

// TestCodexSafetyStandaloneFetchesNoTeamLocks: standalone with a pinned team
// signing key still never fetches the lock bundle, and a safety deny spools
// nothing.
func TestCodexSafetyStandaloneFetchesNoTeamLocks(t *testing.T) {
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

	out, _ := runHook(t, "PreToolUse", safetyBash("0195c7e4-7777-7000-8000-000000000001", cwd, "echo "+atrFixtureCredential(), "call_1"))
	if decision, reason, _ := parsePreToolUse(t, []byte(out)); decision != "deny" || !strings.Contains(reason, "ATR-") {
		t.Fatalf("PreToolUse answered %q, want the local ATR denial", out)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(home), "bundle")); err == nil {
		t.Fatal("standalone created the team bundle cache")
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}
