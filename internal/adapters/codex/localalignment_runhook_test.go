package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// The local deny and the acknowledge result are rendered through this
// adapter's own contracts, so both upstream contract tests cover them.
func init() {
	root := "/work/obx"
	s := constraints.State{Extracted: constraints.Memory{Constraints: []constraints.Constraint{
		{UID: "u2", ID: "C-2", Text: "do not change example-backend", Source: constraints.SourceExtracted, Revision: 1,
			Check: &constraints.Check{Kind: constraints.KindPathScope, Status: constraints.CheckProposed, Root: root, Deny: []string{root + "/example-backend/**"}}},
		{UID: "u3", ID: "C-3", Text: "only work on frontend code", Source: constraints.SourceExtracted, Revision: 1,
			Check: &constraints.Check{Kind: constraints.KindPathScope, Status: constraints.CheckProposed, Root: root, Allow: []string{root + "/example-fe/**"}}},
	}}}
	p := root + "/example-backend/src/a.ts"
	violation := constraints.Decide(s, []constraints.FileChange{{Path: p, CanonicalPath: p, Op: constraints.OpEdit, Coverage: constraints.CoverageFull}}, constraints.Attempt{ID: "a"})
	unavailable := constraints.Decide(s, []constraints.FileChange{{Op: constraints.OpWrite, Coverage: constraints.CoverageUnavailable, Reason: "the target is a variable"}}, constraints.Attempt{ID: "b"})
	extraContractRows = append(extraContractRows,
		contractRow{name: "local-deny/violation", hook: HookPreToolUse, decision: "deny", reason: violation.Reason},
		contractRow{name: "local-deny/unavailable", hook: HookPreToolUse, decision: "deny", reason: unavailable.Reason},
		contractRow{name: "local-deny/self-ack", hook: HookPreToolUse, decision: "deny", reason: "OpenBox blocked this Bash call. Rule: self-protection/session-commands (OpenBox session commands, built in). Why: the command runs `openbox session`, `openbox ack` or `openbox safety`. Only the developer can acknowledge or change session constraints, from their own terminal."},
		contractRow{name: "local-ack/exception", hook: HookUserPromptSubmit, decision: "block", reason: "OpenBox: acknowledged C-2, C-3 (exception for this session); ask the agent to retry"},
		contractRow{name: "local-ack/refused", hook: HookUserPromptSubmit, decision: "block", reason: "OpenBox: not acknowledged C-2: nothing was checked; reply exception for this action"},
	)
}

func legacyFixtureDir(t *testing.T) string {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test file")
	}
	return filepath.Join(filepath.Dir(here), "..", "..", "constraints", "testdata", "example-fe-legacy")
}

type alignWorkspace struct {
	root, backendFile, loginForm string
}

func writeTree(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// seedAlignment builds the demo layout and a session with C-1..C-3 checked
// as `openbox session constraint check` sets them.
func seedAlignment(t *testing.T, sid string) alignWorkspace {
	t.Helper()
	fx := legacyFixtureDir(t)
	root := t.TempDir()
	for src, rel := range map[string]string{
		"src/globals.css": "example-fe/src/globals.css",
		"src/components/pages/login/organization-login-form.tsx": "example-fe/src/components/pages/login/organization-login-form.tsx",
	} {
		b, err := os.ReadFile(filepath.Join(fx, filepath.FromSlash(src)))
		if err != nil {
			t.Fatal(err)
		}
		writeTree(t, root, rel, string(b))
	}
	writeTree(t, root, "example-fe/package.json", `{"dependencies":{"react":"19.1.0"}}`)
	writeTree(t, root, "example-fe/tsconfig.json", `{}`)
	writeTree(t, root, "example-backend/package.json", `{"dependencies":{"@nestjs/core":"11"}}`)
	writeTree(t, root, "example-backend/src/auth/login-request.dto.ts", "export class LoginRequestDto {\n  org: string;\n}\n")
	if _, err := constraints.Update(goalScope(t, sid, root), func(s *constraints.State) error {
		for _, text := range []string{"follow the OpenBox design system", "do not change example-backend", "only work on frontend code"} {
			constraints.AddConstraint(s, text, constraints.SourceExtracted)
		}
		for id, e := range map[string]constraints.CheckEdit{
			"C-1": {Kind: constraints.KindDesignTokens},
			"C-2": {Kind: constraints.KindPathScope, Deny: []string{"example-backend"}, SetDeny: true},
			"C-3": {Kind: constraints.KindPathScope, Allow: []string{"example-fe"}, SetAllow: true},
		} {
			if c, err := constraints.EditCheck(s, id, e); err != nil || !c.Check.Enforcing() {
				t.Fatalf("check %s: %+v %v", id, c.Check, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return alignWorkspace{root: root,
		backendFile: filepath.Join(root, "example-backend/src/auth/login-request.dto.ts"),
		loginForm:   filepath.Join(root, "example-fe/src/components/pages/login/organization-login-form.tsx")}
}

func alignEnv(t *testing.T) (*fakecore.Server, string) {
	t.Helper()
	// Historical fixtures must not select the developer machine's installed scorer.
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	spool := setHookEnv(t)
	srv := serveVerdictServer(t, `{"verdict":"allow"}`)
	if p, err := devconfig.WorkloadTokenCachePath(); err == nil {
		_ = os.Remove(p)
	}
	t.Setenv(devconfig.EnvLocalConstraints, "1")
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	return srv, spool
}

func codexPreTool(sid, cwd, tool, toolUseID string, input any) string {
	in, _ := json.Marshal(input)
	b, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": sid, "cwd": cwd, "turn_id": "t1",
		"tool_name": tool, "tool_use_id": toolUseID, "tool_input": json.RawMessage(in)})
	return string(b)
}

func codexPrompt(sid, prompt string) string {
	b, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": "/tmp", "turn_id": "t1", "prompt": prompt})
	return string(b)
}

// backendPatch is a multi-file apply_patch touching the backend and the
// frontend.
func (w alignWorkspace) backendPatch(sid, toolUseID string) string {
	patch := "*** Begin Patch\n*** Update File: example-backend/src/auth/login-request.dto.ts\n@@\n-  org: string;\n+  organization: string;\n" +
		"*** Add File: example-fe/src/org.ts\n+export const field = 'organization';\n*** End Patch\n"
	return codexPreTool(sid, w.root, "apply_patch", toolUseID, map[string]string{"command": patch})
}

func spoolLines(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, err := os.ReadFile(p); err == nil {
				n += strings.Count(string(b), "\n")
			}
		}
		return nil
	})
	return n
}

func TestLocalGate_DenyRendersQuotedConstraint_Codex(t *testing.T) {
	srv, spool := alignEnv(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	const sid = "thr-align-deny"
	w := seedAlignment(t, sid)
	out, _ := runHook(t, "PreToolUse", w.backendPatch(sid, "call-1"))
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout = %q, want one line", out)
	}
	d, reason, updated := parsePreToolUse(t, []byte(out))
	if d != codexDecisionDeny || updated != nil {
		t.Fatalf("decision %q updatedInput %s", d, updated)
	}
	for _, want := range []string{"C-2", "do not change example-backend", "C-3", "only work on frontend code", "login-request.dto.ts", "Revise the proposed action"} {
		if !strings.Contains(reason, want) {
			t.Errorf("deny reason missing %q:\n%s", want, reason)
		}
	}
	if srv.Hits() != 0 || spoolLines(t, spool) != 0 {
		t.Errorf("local deny reached core (%d) or the spool (%d)", srv.Hits(), spoolLines(t, spool))
	}
}

func TestHookRun_AckConsumedNotSpooled_Codex(t *testing.T) {
	// The developer confirmed each lasting answer (the confirmation
	// process itself is covered by cmd/openbox and hookflow tests).
	approvalsigtest.Confirmed(t, false)
	srv, spool := alignEnv(t)
	const sid = "thr-align-ack"
	w := seedAlignment(t, sid)
	seedLegacyPendingFindings(t, w.backendPatch(sid, "call-2"))

	out, _ := runHook(t, "UserPromptSubmit", codexPrompt(sid, `ack C-2 C-3 exception "backend DTO rename is required"`))
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout = %q, want one line", out)
	}
	var line struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(out), &line); err != nil {
		t.Fatal(err)
	}
	if line.Decision != codexPromptDecisionBlock || line.Reason != "OpenBox: acknowledged C-2, C-3 (exception for this session); ask the agent to retry" {
		t.Fatalf("ack line = %+v", line)
	}
	if srv.Hits() != 0 {
		t.Errorf("the ack reached core %d time(s)", srv.Hits())
	}
	if n := spoolLines(t, spool); n != 0 {
		t.Errorf("the ack was spooled (%d line(s))", n)
	}
	if s, _ := constraints.Load(goalScopeOf(t, sid)); len(s.Latches) != 2 || s.PendingExtraction != nil {
		t.Fatalf("state = latches %+v pending extraction %+v", s.Latches, s.PendingExtraction)
	}
	// The retry passes the local check and goes through the core gate.
	if out, _ := runHook(t, "PreToolUse", w.backendPatch(sid, "call-3")); !conformance.ContextOnlyToolAllow(out) {
		t.Fatalf("retry wrote %q", out)
	}
	if srv.Hits() == 0 {
		t.Fatal("the retry never reached the core gate")
	}
}

func TestSelfAck_HookRun_Codex(t *testing.T) {
	srv, _ := alignEnv(t)
	const sid = "thr-align-self"
	w := seedAlignment(t, sid)
	const help = " Only the developer can acknowledge or change session constraints, from their own terminal."
	for _, tc := range []struct{ cmd, want string }{
		{"openbox session ack C-2 exception the agent says so",
			"OpenBox blocked this Bash call. Rule: self-protection/session-commands (OpenBox session commands, built in). Why: the command runs `openbox session`, `openbox ack` or `openbox safety`." + help},
		{"launchctl bootout gui/501/ai.openbox.lms",
			"OpenBox blocked this Bash call. Rule: self-protection/launchd (OpenBox background jobs, built in). Why: the command stops an OpenBox launchd job." + help},
	} {
		out, _ := runHook(t, "PreToolUse", codexPreTool(sid, w.root, "Bash", "call-4", map[string]string{"command": tc.cmd}))
		d, reason, _ := parsePreToolUse(t, []byte(out))
		if d != codexDecisionDeny || !strings.HasPrefix(reason, "DENY — ") || !strings.Contains(reason, tc.want) {
			t.Fatalf("%q: decision %q reason %q\nwant %q", tc.cmd, d, reason, tc.want)
		}
	}
	if srv.Hits() != 0 {
		t.Error("a self-ack denial reached core")
	}
}

// The earlier local gate persisted open findings for a later developer reply.
// Exercise those existing records without making a new Catalyst denial mint one.
func seedLegacyPendingFindings(t *testing.T, payload string) {
	t.Helper()
	var ev HookEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		t.Fatal(err)
	}
	scope := goalScope(t, ev.SessionID, ev.Cwd)
	changes := constraints.Normalise(ev.ToolName, ev.ToolInput, ev.Cwd, os.ReadFile)
	attempt := constraints.NewAttempt(ev.ToolName, ev.ToolInput, ev.Cwd, ev.ToolUseID)
	_, err := constraints.Update(scope, func(state *constraints.State) error {
		d := constraints.Decide(*state, changes, attempt)
		d.Record(state, time.Now())
		if len(state.Pending) != 2 {
			t.Fatalf("legacy gate created %d pending findings", len(state.Pending))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
