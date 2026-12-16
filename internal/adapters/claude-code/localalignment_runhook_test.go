package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// legacyFixtureDir is internal/constraints/testdata/example-fe-legacy, found
// from this file (TestMain moves the cwd).
func legacyFixtureDir(t *testing.T) string {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test file")
	}
	return filepath.Join(filepath.Dir(here), "..", "..", "constraints", "testdata", "example-fe-legacy")
}

// alignWorkspace is the demo layout with C-1..C-3 checked the way
// `openbox session constraint check` sets them.
type alignWorkspace struct {
	root, backendFile, loginForm string
}

func seedAlignment(t *testing.T, sid string) alignWorkspace {
	t.Helper()
	fx := legacyFixtureDir(t)
	root := t.TempDir()
	copyFile := func(src, rel string) {
		b, err := os.ReadFile(filepath.Join(fx, filepath.FromSlash(src)))
		if err != nil {
			t.Fatal(err)
		}
		writeTree(t, root, rel, string(b))
	}
	copyFile("src/globals.css", "example-fe/src/globals.css")
	copyFile("src/components/pages/login/organization-login-form.tsx", "example-fe/src/components/pages/login/organization-login-form.tsx")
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

// alignEnv is a hook environment with local constraints on and an allowing
// fake core whose hits the case can count.
func alignEnv(t *testing.T) (*fakecore.Server, string) {
	t.Helper()
	findingsEnv(t, false)
	isolateConfig(t)
	spool := t.TempDir()
	t.Setenv("OPENBOX_SPOOL_DIR", spool)
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	url, srv := serveEvaluate(t, `{"verdict":"allow"}`, 200, 0)
	evalCreds(t, url)
	t.Setenv(devconfig.EnvLocalConstraints, "1")
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	return srv, spool
}

func preToolPayload(sid, cwd, tool, toolUseID string, input any) string {
	in, _ := json.Marshal(input)
	b, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": sid, "cwd": cwd,
		"tool_name": tool, "tool_use_id": toolUseID, "tool_input": json.RawMessage(in)})
	return string(b)
}

func (w alignWorkspace) backendEdit(sid, toolUseID string) string {
	return preToolPayload(sid, w.root, "Edit", toolUseID, map[string]string{
		"file_path": w.backendFile, "old_string": "org: string;", "new_string": "organization: string;"})
}

// denyOf reads a PreToolUse deny line.
func denyOf(t *testing.T, out string) (decision, reason string) {
	t.Helper()
	lines := hookLines(t, out)
	if len(lines) != 1 {
		t.Fatalf("%d stdout lines, want 1: %q", len(lines), out)
	}
	h, _ := lines[0]["hookSpecificOutput"].(map[string]any)
	decision, _ = h["permissionDecision"].(string)
	reason, _ = h["permissionDecisionReason"].(string)
	return decision, reason
}

// spoolLines counts every line under the spool directory.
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

func TestLocalGate_DenyRendersQuotedConstraint_Claude(t *testing.T) {
	alignEnv(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	const sid = "sess-align-deny"
	w := seedAlignment(t, sid)
	decision, reason := denyOf(t, runHookOut(t, "PreToolUse", w.backendEdit(sid, "toolu_1")))
	if decision != ccDecisionDeny {
		t.Fatalf("permissionDecision = %q", decision)
	}
	for _, want := range []string{"C-2", "do not change example-backend", "C-3", "only work on frontend code", "login-request.dto.ts", "Revise the proposed action"} {
		if !strings.Contains(reason, want) {
			t.Errorf("deny reason missing %q:\n%s", want, reason)
		}
	}
	s, _ := constraints.Load(goalScopeOf(t, sid))
	if len(s.Pending) != 0 {
		t.Errorf("pending = %+v", s.Pending)
	}
}

// A call no local check objects to goes to the existing core gate, which
// decides exactly as it would without the feature.
func TestLocalGate_AllowFallsThroughToCoreGate(t *testing.T) {
	srv, _ := alignEnv(t)
	const sid = "sess-align-allow"
	w := seedAlignment(t, sid)
	legacy := `    <div className="flex min-h-screen items-center justify-center bg-linear-to-br from-[#142b57] via-[#19468f] to-[#1750b6] p-4">`
	out := runHookOut(t, "PreToolUse", preToolPayload(sid, w.root, "Edit", "toolu_2", map[string]string{
		"file_path": w.loginForm, "old_string": legacy, "new_string": strings.Replace(legacy, " p-4", " p-6", 1)}))
	if !conformance.ContextOnlyToolAllow(out) {
		t.Fatalf("an allowed edit wrote %q", out)
	}
	if srv.Hits() == 0 {
		t.Fatal("the allowed edit never reached the core gate")
	}
	// With core denying instead, the same edit is core's deny, not ours.
	url, deny := serveEvaluate(t, `{"verdict":"block","reason":"core policy says no"}`, 200, 0)
	evalCreds(t, url)
	_, reason := denyOf(t, runHookOut(t, "PreToolUse", preToolPayload(sid, w.root, "Edit", "toolu_3", map[string]string{
		"file_path": w.loginForm, "old_string": legacy, "new_string": strings.Replace(legacy, " p-4", " p-6", 1)})))
	if deny.Hits() == 0 || !strings.Contains(reason, "core policy says no") {
		t.Fatalf("core verdict not applied: hits %d reason %q", deny.Hits(), reason)
	}
}

func TestLocalGate_NoEvaluateOnLocalDeny(t *testing.T) {
	srv, spool := alignEnv(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	const sid = "sess-align-noeval"
	w := seedAlignment(t, sid)
	old := `<h2 className="text-card-foreground mb-6 text-xl font-semibold">`
	for i, payload := range []string{
		w.backendEdit(sid, "toolu_4"),
		preToolPayload(sid, w.root, "Edit", "toolu_5", map[string]string{
			"file_path": w.loginForm, "old_string": old, "new_string": strings.Replace(old, "text-card-foreground", "text-[#ff5a1f]", 1)}),
	} {
		decision, reason := denyOf(t, runHookOut(t, "PreToolUse", payload))
		if decision != ccDecisionDeny {
			t.Fatalf("call %d: decision %q", i, decision)
		}
		if i == 1 && (!strings.Contains(reason, "C-1") || !strings.Contains(reason, "organization-login-form.tsx")) {
			t.Errorf("token deny does not quote the match:\n%s", reason)
		}
	}
	if n := srv.Hits(); n != 0 {
		t.Errorf("locally denied calls made %d core request(s)", n)
	}
	if n := spoolLines(t, spool); n != 0 {
		t.Errorf("locally denied calls spooled %d line(s)", n)
	}
}

func TestHookRun_AckConsumedNotSpooled_Claude(t *testing.T) {
	// The developer confirmed each lasting answer (the confirmation
	// process itself is covered by cmd/openbox and hookflow tests).
	approvalsigtest.Confirmed(t, false)
	srv, spool := alignEnv(t)
	const sid = "sess-align-ack"
	w := seedAlignment(t, sid)
	seedLegacyPendingFindings(t, w.backendEdit(sid, "toolu_6"))

	out := runHookOut(t, "UserPromptSubmit", promptPayload(sid, `ack C-2 C-3 exception "backend DTO rename is required"`))
	lines := hookLines(t, out)
	if len(lines) != 1 {
		t.Fatalf("%d stdout lines, want 1: %q", len(lines), out)
	}
	if lines[0]["decision"] != ccPromptDecisionBlock ||
		lines[0]["reason"] != "OpenBox: acknowledged C-2, C-3 (exception for this session); ask the agent to retry" {
		t.Fatalf("ack line = %v", lines[0])
	}
	if n := srv.Hits(); n != 0 {
		t.Errorf("the ack reached core %d time(s)", n)
	}
	if n := spoolLines(t, spool); n != 0 {
		t.Errorf("the ack was spooled (%d line(s))", n)
	}
	s, _ := constraints.Load(goalScopeOf(t, sid))
	if s.PromptRevision != 0 || s.PendingExtraction != nil {
		t.Errorf("the ack was queued for extraction: %+v", s.PendingExtraction)
	}
	if len(s.Latches) != 2 {
		t.Fatalf("latches = %+v", s.Latches)
	}
	// The retry passes the local check and goes through the core gate.
	if out := runHookOut(t, "PreToolUse", w.backendEdit(sid, "toolu_7")); !conformance.ContextOnlyToolAllow(out) {
		t.Fatalf("retry after the exception wrote %q", out)
	}
	if srv.Hits() == 0 {
		t.Fatal("the retry never reached the core gate")
	}
	// An ack naming an id the session does not have is consumed too, with
	// a line naming the id: its reason never reaches the model or core.
	before := srv.Hits()
	unknown := hookLines(t, runHookOut(t, "UserPromptSubmit", promptPayload(sid, "ack C-9 exception nope")))
	if len(unknown) != 1 || unknown[0]["decision"] != ccPromptDecisionBlock || !strings.Contains(unknown[0]["reason"].(string), "C-9") {
		t.Errorf("unknown id ack = %v, want one block line naming C-9", unknown)
	}
	if srv.Hits() != before {
		t.Error("an unknown-id ack reached core")
	}
}

func TestSelfAck_HookRun_Claude(t *testing.T) {
	srv, _ := alignEnv(t)
	const sid = "sess-align-self"
	w := seedAlignment(t, sid)
	home, _ := devconfig.Home()
	const help = " Only the developer can acknowledge or change session constraints, from their own terminal."
	for _, tc := range []struct{ payload, want string }{
		{preToolPayload(sid, w.root, "Bash", "toolu_8", map[string]string{"command": "openbox session ack C-2 exception the agent says so"}),
			"OpenBox blocked this Bash call. Rule: self-protection/session-commands (OpenBox session commands, built in). Why: the command runs `openbox session`, `openbox ack` or `openbox safety`." + help},
		{preToolPayload(sid, w.root, "Write", "toolu_9", map[string]string{"file_path": filepath.Join(home, provider, "sessions", "x.json"), "content": "{}"}),
			"OpenBox blocked this Write call. Rule: self-protection/openbox-files (OpenBox session, config and helper files, built in). Why: the change edits OpenBox's own session, config or helper files." + help},
	} {
		decision, reason := denyOf(t, runHookOut(t, "PreToolUse", tc.payload))
		if decision != ccDecisionDeny || !strings.HasPrefix(reason, "DENY — ") || !strings.Contains(reason, tc.want) {
			t.Fatalf("self-ack refusal = %q %q\nwant %q", decision, reason, tc.want)
		}
	}
	if srv.Hits() != 0 {
		t.Errorf("a self-ack denial reached core")
	}
	if s, _ := constraints.Load(goalScopeOf(t, sid)); len(s.Latches) != 0 {
		t.Errorf("latched by the agent: %+v", s.Latches)
	}
}

func alignmentWarning(t *testing.T, output string, parts ...string) {
	t.Helper()
	lines := hookLines(t, output)
	if len(lines) != 1 {
		t.Fatalf("expected one warning response, got %d", len(lines))
	}
	fields, _ := lines[0]["hookSpecificOutput"].(map[string]any)
	_, context := contextOf(lines[0])
	if lines[0]["decision"] != nil || lines[0]["continue"] != nil || fields["permissionDecision"] != nil {
		t.Fatal("warning returned a Catalyst permission decision")
	}
	for _, part := range parts {
		if !strings.Contains(context, part) {
			t.Errorf("warning omits %q: %s", part, context)
		}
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
