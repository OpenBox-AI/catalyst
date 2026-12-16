package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
)

// TestStandaloneNoEgress is the standalone tripwire: with mode standalone, a
// whole session (start, prompt, tool call, permission request, tool result,
// stop and end) must never build a server client,
// never dial a non-loopback host, and leave nothing spooled for a child
// process (the force-flusher, the extraction child) to send later, since
// those bypass http.DefaultTransport.
func TestStandaloneNoEgress(t *testing.T) {
	standaloneHookEnv(t)

	cwd := standaloneRuleCheckout(t)
	cwdJSON, _ := json.Marshal(cwd)
	editInput, _ := json.Marshal(map[string]string{"file_path": filepath.Join(cwd, "forbidden", "x.txt"), "old_string": "a", "new_string": "b"})

	armEgressTripwire(t)

	const sid = "standalone-egress"
	prompt, _ := json.Marshal("tidy the README")
	var preToolUse string
	for _, step := range []struct{ hook, payload string }{
		{"SessionStart", `{"hook_event_name":"SessionStart","session_id":"` + sid + `","cwd":` + string(cwdJSON) + `,"source":"startup"}`},
		{"UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"` + sid + `","cwd":` + string(cwdJSON) + `,"prompt":` + string(prompt) + `}`},
		{"PreToolUse", `{"hook_event_name":"PreToolUse","session_id":"` + sid + `","cwd":` + string(cwdJSON) + `,"tool_name":"Edit","tool_input":` + string(editInput) + `}`},
		{"PermissionRequest", `{"hook_event_name":"PermissionRequest","session_id":"` + sid + `","cwd":` + string(cwdJSON) + `,"tool_name":"Bash","tool_input":{"command":"ls -la"}}`},
		{"PostToolUse", `{"hook_event_name":"PostToolUse","session_id":"` + sid + `","cwd":` + string(cwdJSON) + `,"tool_name":"Bash","tool_input":{"command":"ls"},"tool_response":{"stdout":"README.md"}}`},
		{"Stop", `{"hook_event_name":"Stop","session_id":"` + sid + `","cwd":` + string(cwdJSON) + `}`},
		{"SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"` + sid + `","cwd":` + string(cwdJSON) + `,"reason":"other"}`},
	} {
		var out bytes.Buffer
		RunHook(step.hook, strings.NewReader(step.payload), &out, nopLogger())
		if step.hook == "PreToolUse" {
			preToolUse = out.String()
		}
	}

	if !conformance.ToolDenial(preToolUse, "no-forbidden") {
		t.Fatalf("local rule did not hold the edit: %s", preToolUse)
	}

	assertSpoolEmpty(t, DefaultSpoolDir())
}

// standaloneHookEnv is a standalone install of this adapter in fresh
// directories: a local identity, a standalone dev.json and no server
// credentials. It returns the OpenBox home. It pins local_constraints.action to
// block for every caller, because the scenarios built on it exercise the Block
// flow; the shipped default is Warn, which standaloneHookEnvWithAction(t, "")
// leaves unset and TestStandaloneDefaultActionWarnsThroughTheHook drives.
func standaloneHookEnv(t *testing.T) string {
	t.Helper()
	return standaloneHookEnvWithAction(t, devconfig.LocalActionBlock)
}

// standaloneHookEnvWithAction is standaloneHookEnv with dev.json's
// local_constraints.action set to action; an empty action writes no
// local_constraints key, which is what a standalone init leaves.
func standaloneHookEnvWithAction(t *testing.T, action string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	sinks := t.TempDir()
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(sinks, "enforcements.jsonl"))
	t.Setenv(devconfig.EnvPendingApprovalDir, filepath.Join(sinks, "pending-approvals"))
	t.Setenv("OPENBOX_ADVISORY_FILE", filepath.Join(sinks, "advisories.jsonl"))
	t.Setenv(devconfig.EnvSpoolDir, "")
	os.Unsetenv(devconfig.EnvSpoolDir)
	t.Setenv(devconfig.EnvSpoolRoot, t.TempDir())
	for _, name := range []string{envAPIKeyDirect, envWorkloadPrivateKey, envAgentID, envBaseURL, devconfig.EnvDID} {
		t.Setenv(name, "")
	}

	release, err := devconfig.BindProvider("claude-code")
	if err != nil {
		t.Fatalf("bind claude-code: %v", err)
	}
	t.Cleanup(release)

	id, err := identity.Ensure(home)
	if err != nil {
		t.Fatalf("local identity: %v", err)
	}
	cfgPath, err := devconfig.DevConfigWritePathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envConfigPath, cfgPath)
	off := false
	update := devconfig.Update{Mode: devconfig.ModeStandalone, AgentID: id.AgentID, Telemetry: &off}
	if action != "" {
		update.LocalConstraints = &devconfig.LocalConstraintsConfig{Action: action}
	}
	if err := devconfig.WriteConfig(cfgPath, update); err != nil {
		t.Fatalf("write standalone dev.json: %v", err)
	}
	return home
}

// standaloneRuleCheckout is a checkout with no git remote holding one repo
// rule that blocks any change under forbidden/.
func standaloneRuleCheckout(t *testing.T) string {
	t.Helper()
	cwd := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(filepath.Join(cwd, ".openbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if canon, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = canon
	}
	rules := "version: 1\nrules:\n" +
		"  - label: no-forbidden\n" +
		"    instruction: Leave the forbidden directory alone\n" +
		"    check:\n      kind: path_scope\n      deny: [\"forbidden/**\"]\n" +
		"    on_violation: block\n" +
		"    on_timeout: block\n" +
		"    owner: me\n"
	if err := os.WriteFile(filepath.Join(cwd, ".openbox", "constraints.yaml"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	return cwd
}

// assertLocalBlock fails unless the gated call was denied by the local rule,
// naming its handle and the reply it allows.
func assertLocalBlock(t *testing.T, stdout string) {
	t.Helper()
	for _, want := range []string{"O-1", "no-forbidden: violation at forbidden/x.txt", "blocked (feedback O-1 valid|wrong)"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("PreToolUse stdout = %q; want the local rule's deny containing %q", stdout, want)
		}
	}
}

// armEgressTripwire fails the test on any server client construction and on
// any dial through http.DefaultTransport to a host other than loopback.
func armEgressTripwire(t *testing.T) {
	t.Helper()
	client.OnNew = func() { t.Errorf("standalone built a server client") }
	t.Cleanup(func() { client.OnNew = nil })

	prev := http.DefaultTransport
	http.DefaultTransport = loopbackOnly{t: t, next: prev}
	t.Cleanup(func() { http.DefaultTransport = prev })
}

type loopbackOnly struct {
	t    *testing.T
	next http.RoundTripper
}

func (l loopbackOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	if host != "127.0.0.1" && host != "::1" {
		l.t.Errorf("standalone dialled a non-loopback host: %s", r.URL.Redacted())
		return nil, fmt.Errorf("egress to %s refused by the standalone tripwire", net.JoinHostPort(host, r.URL.Port()))
	}
	return l.next.RoundTrip(r)
}

// assertSpoolEmpty fails on any file under the spool directory, the started
// markers included: a queued record is egress deferred to a child process.
func assertSpoolEmpty(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
		t.Errorf("standalone left a started marker directory in %s", dir)
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // an absent spool directory is the expected state
		}
		if !d.IsDir() {
			t.Errorf("standalone spooled %s", p)
		}
		return nil
	})
}

// TestStandaloneVerdictWithoutAMatchingRule: standalone still decides a call
// when no rule file exists (the pack is ready-empty) and when the rule file
// has no rule the call matches. Each call is allowed by the local evaluator,
// recorded, and nothing leaves the machine.
func TestStandaloneVerdictWithoutAMatchingRule(t *testing.T) {
	for _, tc := range []struct {
		name     string
		checkout func(t *testing.T) string
	}{
		{"no rule file", func(t *testing.T) string { return t.TempDir() }},
		{"rule file that does not match", standaloneRuleCheckout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			standaloneHookEnv(t)
			armEgressTripwire(t)
			cwd := tc.checkout(t)
			edit := map[string]string{"file_path": filepath.Join(cwd, "src", "x.txt"), "old_string": "a", "new_string": "b"}
			if out := runHookOut(t, "PreToolUse", preToolPayload("standalone-verdict", cwd, "Edit", "toolu_v", edit)); !conformance.ContextOnlyToolAllow(out) {
				t.Fatalf("PreToolUse answered %q, want an allow", out)
			}
			raw, err := hookflow.ReadSegments(os.Getenv(devconfig.EnvEnforcementFile))
			if err != nil {
				t.Fatalf("no enforcement record: %v", err)
			}
			var rec struct {
				Verdict string `json:"verdict"`
				Source  string `json:"source"`
			}
			if err := json.Unmarshal(bytes.TrimSpace(raw), &rec); err != nil || rec.Verdict != "ALLOW" || rec.Source != "evaluate" {
				t.Fatalf("enforcement record = %s (%v), want one evaluated ALLOW", raw, err)
			}
			assertSpoolEmpty(t, DefaultSpoolDir())
		})
	}
}
