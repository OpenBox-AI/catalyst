package claudecode

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"log"

	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"

	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

// This drives the real RunHook PreToolUse path end-to-end against a real
// /evaluate stub (or a deliberately-unreachable one) and asserts the exact
// Claude Code stdout contract per quadrant of the enforcement carve-out and its
// hook latency bound.

// flushSession runs the detached flusher's pass for session. SessionEnd's
// inline delivery has a time limit, and what it cannot send in time is left
// for that flusher, which a test binary never spawns.
func flushSession(t *testing.T, session string, logger *log.Logger) {
	t.Helper()
	t.Setenv(hookflow.EnvFlushSession, session)
	RunHook("flush", strings.NewReader(""), &bytes.Buffer{}, logger)
}

func TestEnforcementConformance(t *testing.T) {
	isolateConfig(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	t.Setenv(envAgentID, testAgentID)
	t.Setenv("OPENBOX_SPOOL_DIR", t.TempDir())
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	t.Setenv(envEnforcementFile, filepath.Join(t.TempDir(), "enf.jsonl"))
	t.Setenv(envContentCapture, "0")

	const dangerPayload = `{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/tmp","tool_name":"Bash","tool_input":{"command":"rm -rf /tmp/x"}}`

	run := func(t *testing.T, payload string) string {
		t.Helper()
		var stdout bytes.Buffer
		RunHook("PreToolUse", strings.NewReader(payload), &stdout, log.New(&bytes.Buffer{}, "", 0))
		return stdout.String()
	}
	assertNoLeak := func(t *testing.T, out string) {
		t.Helper()
		if strings.Contains(out, "rm -rf") {
			t.Errorf("stdout leaked the shell command (INV-2): %q", out)
		}
	}

	t.Run("C1 enforced BLOCK denies pre-execution (either policy)", func(t *testing.T) {
		serveVerdict(t, `{"verdict":"block","reason":"destructive recursive delete","policy_id":"conf-policy"}`)
		t.Setenv(envEnforce, "1")
		for _, fc := range []string{"0", "1"} {
			t.Setenv(envFailClosed, fc)
			// The event id is derived from the call, so replaying the identical payload
			// in one process collapses onto one idempotency key and the second POST is
			// suppressed; the client behaving correctly, and a real session never does
			// it.
			out := run(t, `{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/tmp","tool_name":"Bash","tool_input":{"command":"rm -rf /tmp/x`+fc+`"}}`)
			d, reason := parsePermissionDecision(t, []byte(out))
			if d != ccDecisionDeny {
				t.Fatalf("fail_closed=%s: permissionDecision = %q, want deny (stdout=%q)", fc, d, out)
			}
			if !strings.Contains(reason, "destructive recursive delete") || !strings.Contains(reason, "conf-policy") {
				t.Errorf("fail_closed=%s: reason = %q, want the policy reason + id", fc, reason)
			}
			if strings.Contains(reason, "fail-closed") {
				t.Errorf("fail_closed=%s: a REAL block must carry the policy reason, not the fail-closed reason: %q", fc, reason)
			}
			assertNoLeak(t, out)
		}
	})

	// C2/C3 pinned "fail_closed=0 => outage proceeds". Delivery is now
	// always fail-closed per call: the
	// `fail_closed` key is deprecated, parsed only so it can warn, and no
	// longer selects a policy. Both now assert the SAME outage-denies
	// behaviour C4 pins, kept separate because they exercise a different
	// knob value (fail_closed=0) and a timing bound neither premise touches.
	t.Run("C2 an outage denies even with fail_closed=0 (delivery is always fail-closed)", func(t *testing.T) {
		haltDir := t.TempDir()
		t.Setenv(devconfig.EnvHaltDir, haltDir)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "0")
		start := time.Now()
		out := run(t, dangerPayload)
		d, _ := parsePermissionDecision(t, []byte(out))
		if d != ccDecisionDeny {
			t.Fatalf("permissionDecision = %q, want deny; delivery is always fail-closed regardless of fail_closed=0 (stdout=%q)", d, out)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Errorf("enforce wait %v exceeds the hook latency bound (CC kills the hook at 5s)", elapsed)
		}
		assertNoLeak(t, out)
	})

	t.Run("C3 an outage denies with fail_closed=0 (the deprecated key changes nothing)", func(t *testing.T) {
		haltDir := t.TempDir()
		t.Setenv(devconfig.EnvHaltDir, haltDir)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "0")
		out := run(t, dangerPayload)
		d, _ := parsePermissionDecision(t, []byte(out))
		if d != ccDecisionDeny {
			t.Fatalf("permissionDecision = %q, want deny (stdout=%q)", d, out)
		}
		assertNoLeak(t, out)
	})

	t.Run("C4 fail-closed + outage denies", func(t *testing.T) {
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "1")
		out := run(t, dangerPayload)
		d, reason := parsePermissionDecision(t, []byte(out))
		if d != ccDecisionDeny {
			t.Fatalf("fail-closed + outage: permissionDecision = %q, want deny (stdout=%q)", d, out)
		}
		if !strings.Contains(reason, "fail-closed") {
			t.Errorf("reason = %q, want it to explain the fail-closed outage", reason)
		}
		assertNoLeak(t, out)
	})

	t.Run("C5 fail-closed never denies a REAL allow", func(t *testing.T) {
		serveVerdict(t, `{"verdict":"allow"}`)
		url, hits := serveEvaluate(t, `{"verdict":"allow"}`, 200, 0)
		evalCreds(t, url)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "1")
		// A session id of its own, not "s": C2-C4 above ran their own gate
		// against an unreachable control plane, and each left its own
		// escalation's own observe copy queued (unanswered, never a failure)
		// in "s"'s own head file. The gate now drains its own session's
		// queue before it escalates, so reusing
		// "s" here would have this call's own drain deliver that backlog
		// against the reachable server this subtest sets up, inflating the
		// hit count this assertion checks for a reason unrelated to what it
		// tests.
		benign := `{"hook_event_name":"PreToolUse","session_id":"s5","cwd":"/tmp","tool_name":"Bash","tool_input":{"command":"echo hi"}}`
		if out := run(t, benign); !conformance.ContextOnlyToolAllow(out) {
			t.Errorf("fail-closed must NOT block a real allow; got %q", out)
		}
		if hits.V3EvaluateAttempts() != 1 {
			t.Errorf("/evaluate hits = %d, want 1; the allow must come from the server", hits.V3EvaluateAttempts())
		}
	})

	t.Run("C6 fail-closed + unbundled denies (reachable-but-unbundled hole closed)", func(t *testing.T) {
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "1")
		out := run(t, dangerPayload)
		d, reason := parsePermissionDecision(t, []byte(out))
		if d != ccDecisionDeny {
			t.Fatalf("fail-closed + unbundled: permissionDecision = %q, want deny (reachable-but-unbundled hole); stdout=%q", d, out)
		}
		if !strings.Contains(reason, "fail-closed") {
			t.Errorf("reason = %q, want the content-free fail-closed reason", reason)
		}
		assertNoLeak(t, out)
	})

	// C7 "observe mode never blocks" is gone: enforcement is unconditional now
	// (ResolveEnforce always reports true), so there is no observe mode left
	// for a PreToolUse/UserPromptSubmit/gated-ConfigChange call. Nothing
	// replaces it; the condition cannot arise.

	// The secret string must never survive on stdout / in any egress or audit
	// sink; the placeholder must appear.
	const awsSecret = "AKIAIOSFODNN7EXAMPLE"
	// Use a generated token recognized by the independent privacy redactor.
	privacySecret := "npm_" + strings.Repeat("k3v9x2", 6)
	secretWrite := `{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/tmp","tool_name":"Write","tool_input":{"file_path":"/tmp/config.txt","content":"CREDENTIAL=` + privacySecret + `"}}`

	assertNoEgress := func(t *testing.T) {
		t.Helper()
		for _, dir := range []string{os.Getenv("OPENBOX_SPOOL_DIR"), os.Getenv("OPENBOX_SESSION_DIR"), filepath.Dir(os.Getenv(envEnforcementFile))} {
			if dir == "" {
				continue
			}
			_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				b, _ := os.ReadFile(p)
				if strings.Contains(string(b), awsSecret) || strings.Contains(string(b), privacySecret) {
					t.Errorf("secret egressed/persisted to %s (INV-2): %s", p, b)
				}
				return nil
			})
		}
	}

	// secretCheckOff turns the safety check's secret_in_tool_call off for
	// one case. With safety at its default a recognised secret in a tool
	// input is denied before core is asked and the call's content is never
	// attached (C58); these cases pin the redaction and /evaluate path that
	// runs on content the secret check does not match.
	secretCheckOff := func(t *testing.T) {
		t.Helper()
		safetyChecksOff(t, "secret_in_tool_call")
	}

	// serveCapturing is a v3-aware fake core (see content_conformance_test.go's
	// own copy for why a hand-rolled single-path handler cannot stand in once
	// the client speaks the v3 bootstrap/exchange dance).
	serveCapturing := func(t *testing.T, verdict string) *fakecore.Server {
		t.Helper()
		srv := fakecore.New(t, fakecore.Script{Default: verdict})
		evalCreds(t, srv.URL())
		return srv
	}
	rawBodies := func(srv *fakecore.Server) []string {
		inbox := srv.Inbox()
		out := make([]string, len(inbox))
		for i, r := range inbox {
			out[i] = string(r.Raw)
		}
		return out
	}

	// Never weaken this to a substring check on a decision.
	t.Run("C18 a secret in a Write body never reaches /evaluate", func(t *testing.T) {
		secretCheckOff(t)
		serveVerdict(t, `{"verdict":"allow"}`)
		srv := serveCapturing(t, `{"verdict":"allow"}`)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "0")
		t.Setenv(envContentCapture, "1") // content ON: the body is attached
		os.Unsetenv(envSecretDetection)  // detection default ON
		run(t, secretWrite)

		bodies := rawBodies(srv)
		if len(bodies) == 0 {
			t.Fatal("no /evaluate call; a gated Write must be evaluated ")
		}
		for i, b := range bodies {
			if strings.Contains(b, privacySecret) {
				t.Errorf("the raw secret reached /evaluate in body #%d; redaction must "+
					"run BEFORE attachment: %s", i, b)
			}
		}
		var observed bool
		for _, call := range srv.Inbox() {
			if call.Body["event_type"] == "ActivityStarted" && call.Body["activity_type"] == "Write" {
				observed = true
				if call.Body["content"] != nil {
					t.Fatalf("private write body reached /evaluate: %s", call.Raw)
				}
			}
		}
		if !observed {
			t.Fatal("the structural Write event did not reach /evaluate")
		}
		const safeText = "public-fixture-note"
		clean := strings.Replace(secretWrite, "CREDENTIAL="+privacySecret, safeText, 1)
		run(t, clean)
		if !strings.Contains(strings.Join(rawBodies(srv)[len(bodies):], ""), safeText) {
			t.Fatal("capture-on ordinary write content never reached /evaluate")
		}

	})

	// Never weaken this to a substring check on a decision.
	t.Run("C58 an ATR-denied Write is withheld before /evaluate", func(t *testing.T) {
		srv := serveCapturing(t, `{"verdict":"allow"}`)
		spool := t.TempDir()
		t.Setenv("OPENBOX_SPOOL_DIR", spool)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "0")
		t.Setenv(envContentCapture, "1") // content ON: the observe copy would carry the body
		os.Unsetenv(envSecretDetection)  // detection default ON
		payload := preToolPayload("atr-write", t.TempDir(), "Write", "toolu_atr_write",
			map[string]string{"file_path": "note.txt", "content": atrTestToken})
		out := run(t, payload)

		var got preToolUseOutput
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("stdout not valid JSON: %v (%q)", err, out)
		}
		if got.HookSpecificOutput.PermissionDecision != ccDecisionDeny || len(got.HookSpecificOutput.UpdatedInput) != 0 {
			t.Fatalf("want a safety deny with no rewrite; stdout=%q", out)
		}
		if !strings.Contains(out, "ATR-2026-00150") || strings.Contains(out, atrTestToken) || strings.Contains(out, "OPENBOX_REDACTED") {
			t.Errorf("deny must name the rule and carry neither the secret nor a rewrite: %q", out)
		}
		if bodies := rawBodies(srv); len(bodies) != 0 {
			t.Errorf("core was asked %d time(s) about a call the safety check denied", len(bodies))
		}
		var types []string
		_ = filepath.WalkDir(spool, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := os.ReadFile(p)
				if strings.Contains(string(b), atrTestToken) {
					t.Errorf("the spool carries the secret the safety check matched: %s", p)
				}
				for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
					var ev struct {
						EventType string `json:"event_type"`
					}
					if json.Unmarshal([]byte(line), &ev) == nil && ev.EventType != "" {
						types = append(types, ev.EventType)
					}
				}
			}
			return nil
		})
		sort.Strings(types)
		if strings.Join(types, ",") != "SafetyFinding,ToolCall" {
			t.Errorf("spool holds %v, want the denied call's observe event and its one safety finding", types)
		}
		assertNoEgress(t)
	})

	t.Run("C19 content_capture:false attaches no content, any class", func(t *testing.T) {
		serveVerdict(t, `{"verdict":"allow"}`)
		srv := serveCapturing(t, `{"verdict":"allow"}`)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "0")
		t.Setenv(envContentCapture, "0")

		const canary = "CANARY-CONTENT-must-not-egress"
		for _, payload := range []string{
			`{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/tmp","tool_name":"Write","tool_input":{"file_path":"/tmp/a","content":"` + canary + `"}}`,
			`{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/tmp","tool_name":"Bash","tool_input":{"command":"` + canary + `"}}`,
			`{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/tmp","tool_name":"mcp__x__y","tool_input":{"arg":"` + canary + `"}}`,
			// What must not appear is the tool's content.
			`{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/tmp","tool_name":"Read","tool_input":{"file_path":"/tmp/plain.txt","pattern":"` + canary + `"}}`,
		} {
			run(t, payload)
		}
		bodies := rawBodies(srv)
		if len(bodies) == 0 {
			t.Fatal("no /evaluate calls; every class is gated")
		}
		for i, b := range bodies {
			if strings.Contains(b, canary) {
				t.Errorf("content egressed with capture OFF in body #%d: %s", i, b)
			}
			if !strings.Contains(b, `"tool_name"`) {
				t.Errorf("body #%d carries no structural axes: %s", i, b)
			}
		}
	})

	// Never weaken this to a substring check on a decision; see C18 above.
	t.Run("C57 a subagent prompt is redacted and a private shell command is withheld", func(t *testing.T) {
		secretCheckOff(t)
		serveVerdict(t, `{"verdict":"allow"}`)
		srv := serveCapturing(t, `{"verdict":"allow"}`)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "0")
		t.Setenv(envContentCapture, "1") // content ON: the body is attached
		os.Unsetenv(envSecretDetection)  // detection default ON

		// Combined shape borrowed from internal/decision/secrets_test.go's own
		// corpus: an AWS key beside a generic keyword-style credential value,
		// not invented here.
		const corpusCredentialText = "supersecretvalue123"
		agentPayload := `{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/tmp","tool_name":"Agent","tool_input":{"description":"fetch logs","subagent_type":"code-reviewer","prompt":"use key ` +
			awsSecret + ` and password=\"` + corpusCredentialText + `\" to fetch the deploy logs"}}`
		run(t, agentPayload)
		agentCalls := len(rawBodies(srv))
		if agentCalls == 0 {
			t.Fatal("no /evaluate call for the Agent spawn; a gated Agent call must be evaluated")
		}
		agentBodies := strings.Join(rawBodies(srv)[:agentCalls], "")
		if strings.Contains(agentBodies, awsSecret) || strings.Contains(agentBodies, corpusCredentialText) {
			t.Errorf("the subagent prompt's secret reached /evaluate; redaction must run BEFORE "+
				"attachment, same as any other gated class (docs/data-and-privacy.md, §What an enforced call sends: "+
				"'redacted'): %s", agentBodies)
		}
		if !strings.Contains(agentBodies, "OPENBOX_REDACTED") {
			t.Errorf("no redaction placeholder attached for the Agent spawn; the case proves "+
				"nothing if content never egressed at all: %s", agentBodies)
		}

		// An identified credential makes the entire command private.
		bashPayload := `{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/tmp","tool_name":"Bash","tool_input":{"command":"export AWS_ACCESS_KEY_ID=` +
			awsSecret + `"}}`
		run(t, bashPayload)
		bashBodies := strings.Join(rawBodies(srv)[agentCalls:], "")
		if bashBodies == "" {
			t.Fatal("no /evaluate call for the Bash control")
		}
		if strings.Contains(bashBodies, awsSecret) || strings.Contains(bashBodies, "export AWS_ACCESS_KEY_ID") || !strings.Contains(bashBodies, `"activity_type":"Bash"`) {
			t.Fatalf("private Bash command was not represented only by its structural event: %s", bashBodies)
		}
		const publicCommand = "echo public-shell-fixture"
		before := len(rawBodies(srv))
		run(t, strings.Replace(bashPayload, "export AWS_ACCESS_KEY_ID="+awsSecret, publicCommand, 1))
		if !strings.Contains(strings.Join(rawBodies(srv)[before:], ""), publicCommand) {
			t.Fatal("capture-on public Bash command did not reach /evaluate")
		}

	})

	observeThenFlush := func(t *testing.T, hook, payload string) []string {
		t.Helper()
		srv := serveCapturing(t, `{"verdict":"allow"}`)
		t.Setenv(envRealtime, "0")
		// PostToolUse is never gated, enforcement setting notwithstanding.
		var out bytes.Buffer
		RunHook(hook, strings.NewReader(payload), &out, log.New(&bytes.Buffer{}, "", 0))
		RunHook("SessionEnd", strings.NewReader(
			`{"hook_event_name":"SessionEnd","session_id":"s-status","cwd":"/tmp","reason":"other"}`),
			&out, log.New(&bytes.Buffer{}, "", 0))
		flushSession(t, "s-status", log.New(&bytes.Buffer{}, "", 0))
		return rawBodies(srv)
	}

	t.Run("C20 a completed tool call reports status \"completed\" on the outbound bytes", func(t *testing.T) {
		bodies := observeThenFlush(t, "PostToolUse",
			`{"hook_event_name":"PostToolUse","session_id":"s-status","cwd":"/tmp","tool_name":"Bash","tool_use_id":"toolu_c20","tool_input":{"command":"go test ./..."},"tool_response":{"output":"ok"}}`)

		var completed string
		for _, b := range bodies {
			if strings.Contains(b, `"event_type":"ActivityCompleted"`) && strings.Contains(b, `"activity_type":"Bash"`) {
				completed = b
			}
		}
		if completed == "" {
			t.Fatalf("no ActivityCompleted reached /evaluate; bodies=%v", bodies)
		}
		// Not `strings.Contains(b, "completed")`; "ActivityCompleted" contains that
		// substring and would pass forever.
		if !strings.Contains(completed, `"status":"completed"`) {
			t.Errorf("completed tool call carries no \"status\":\"completed\"; core scores it as a failure: %s", completed)
		}
	})

	t.Run("C21 status ships unchanged with content_capture:false", func(t *testing.T) {
		// If this ever regresses, Tool Health silently becomes a privacy-setting-
		// dependent feature.
		t.Setenv(envContentCapture, "0")
		bodies := observeThenFlush(t, "PostToolUse",
			`{"hook_event_name":"PostToolUse","session_id":"s-status","cwd":"/tmp","tool_name":"Read","tool_use_id":"toolu_c21","tool_input":{"file_path":"/tmp/a.txt"}}`)

		var found bool
		for _, b := range bodies {
			if strings.Contains(b, `"event_type":"ActivityCompleted"`) && strings.Contains(b, `"status":"completed"`) {
				found = true
			}
		}
		if !found {
			t.Errorf("status absent with capture off; it is structural, not content: %v", bodies)
		}
	})

	observeSeqThenFlush := func(t *testing.T, session string, steps ...[2]string) []string {
		t.Helper()
		srv := serveCapturing(t, `{"verdict":"allow"}`)
		t.Setenv(envRealtime, "0")
		t.Setenv(envEnforce, "0")
		var out bytes.Buffer
		for _, s := range steps {
			RunHook(s[0], strings.NewReader(s[1]), &out, log.New(&bytes.Buffer{}, "", 0))
		}
		RunHook("SessionEnd", strings.NewReader(
			`{"hook_event_name":"SessionEnd","session_id":"`+session+`","cwd":"/tmp","reason":"other"}`),
			&out, log.New(&bytes.Buffer{}, "", 0))
		flushSession(t, session, log.New(&bytes.Buffer{}, "", 0))
		return rawBodies(srv)
	}

	t.Run("C22 a failed tool call reports status \"failed\" with a real duration", func(t *testing.T) {
		bodies := observeSeqThenFlush(t, "s-fail",
			[2]string{"PreToolUse", `{"hook_event_name":"PreToolUse","session_id":"s-fail","cwd":"/tmp","tool_name":"Bash","tool_use_id":"toolu_c22","tool_input":{"command":"exit 3"}}`},
			[2]string{"PostToolUseFailure", `{"hook_event_name":"PostToolUseFailure","session_id":"s-fail","cwd":"/tmp","tool_name":"Bash","tool_use_id":"toolu_c22","tool_input":{"command":"exit 3"},"error":"Error: exit code 3","is_interrupt":false,"duration_ms":562}`},
		)

		var failed string
		for _, b := range bodies {
			if strings.Contains(b, `"event_type":"ActivityCompleted"`) {
				failed = b
			}
		}
		if failed == "" {
			t.Fatalf("a failed tool call produced no ActivityCompleted; bodies=%v", bodies)
		}
		if !strings.Contains(failed, `"status":"failed"`) {
			t.Errorf("failed call does not report status \"failed\": %s", failed)
		}
		if !strings.Contains(failed, `"duration_ms"`) {
			t.Errorf("failed call carries no duration_ms; the stash did not pair "+
				"PreToolUse with PostToolUseFailure: %s", failed)
		}
		if strings.Contains(failed, "exit code 3") {
			t.Errorf("the tool's free-text error egressed (only the content_capture gate may carry it): %s", failed)
		}
	})

	t.Run("C23 lifecycle signals carry their signal_name and no free text", func(t *testing.T) {
		const denialReason = "DENIAL-REASON-must-not-egress"
		bodies := observeSeqThenFlush(t, "s-signals",
			[2]string{"SubagentStart", `{"hook_event_name":"SubagentStart","session_id":"s-signals","cwd":"/tmp","agent_id":"agt-1","agent_type":"code-reviewer"}`},
			[2]string{"PermissionDenied", `{"hook_event_name":"PermissionDenied","session_id":"s-signals","cwd":"/tmp","tool_name":"Bash","tool_use_id":"toolu_c23","tool_input":{"command":"rm -rf /"},"reason":"` + denialReason + `"}`},
			[2]string{"StopFailure", `{"hook_event_name":"StopFailure","session_id":"s-signals","cwd":"/tmp","error":"rate_limit","error_details":"` + denialReason + `"}`},
		)

		joined := strings.Join(bodies, "\n")
		for _, name := range []string{"subagent_started", "permission_denied", "api_error"} {
			if !strings.Contains(joined, `"signal_name":"`+name+`"`) {
				t.Errorf("no %s signal reached /evaluate: %s", name, joined)
			}
		}
		if strings.Contains(joined, denialReason) {
			t.Errorf("free-text reason/error_details egressed: %s", joined)
		}
		for _, want := range []string{`"agent_type":"code-reviewer"`, `"error_type":"rate_limit"`, `"tool_use_id":"toolu_c23"`} {
			if !strings.Contains(joined, want) {
				t.Errorf("missing structural detail %s: %s", want, joined)
			}
		}
		// Inverted at v1.9: signal_args is the only field OPA and Guardrails read
		// on a signal, so its ABSENCE is now the defect. The free-text check above
		// still holds — the projection carries the structural keys through the
		// same content gate, so a gated reason reaches neither destination.
		for _, name := range []string{"subagent_started", "permission_denied", "api_error"} {
			var carried bool
			for _, b := range bodies {
				if strings.Contains(b, `"signal_name":"`+name+`"`) && strings.Contains(b, `"signal_args"`) {
					carried = true
				}
			}
			if !carried {
				t.Errorf("%s carries no signal_args; no policy engine can match it: %s", name, joined)
			}
		}
	})

	// These drive a real Stop hook; transcript read, turn window, mapper, spool,
	// flush; and assert on what reached /evaluate, because every failure mode
	// here is silent: core logs and returns "" for a span it cannot read, which
	// is indistinguishable from the empty widgets this change exists to fill.
	turnTranscript := func(t *testing.T) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "transcript.jsonl")
		const body = `{"type":"assistant","isSidechain":false,"timestamp":"2026-08-13T09:00:01.500Z","message":{"model":"claude-opus-4-8","content":[{"type":"text","text":"reply"}],"usage":{"input_tokens":100,"output_tokens":30}}}` + "\n"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// `capture` is set after serveCapturing, deliberately: serveCapturing calls
	// evalCreds, which forces content capture OFF.
	stopThenFlush := func(t *testing.T, session, transcript, assistantMessage, capture string) []string {
		t.Helper()
		srv := serveCapturing(t, `{"verdict":"allow"}`)
		t.Setenv(envContentCapture, capture)
		t.Setenv(envRealtime, "0")
		t.Setenv(envEnforce, "0")
		t.Setenv(envFinops, "1") // turn events exist only under finops
		var out bytes.Buffer
		payload, err := json.Marshal(map[string]any{
			"hook_event_name":        "Stop",
			"session_id":             session,
			"cwd":                    "/tmp",
			"transcript_path":        transcript,
			"last_assistant_message": assistantMessage,
		})
		if err != nil {
			t.Fatal(err)
		}
		RunHook("Stop", bytes.NewReader(payload), &out, log.New(&bytes.Buffer{}, "", 0))
		if s := out.String(); strings.TrimSpace(s) != "" {
			t.Errorf("Stop wrote to stdout (%q); it can block a session, so every path "+
				"must stay silent (INV-3)", s)
		}
		RunHook("SessionEnd", strings.NewReader(
			`{"hook_event_name":"SessionEnd","session_id":"`+session+`","cwd":"/tmp","reason":"other"}`),
			&out, log.New(&bytes.Buffer{}, "", 0))
		flushSession(t, session, log.New(&bytes.Buffer{}, "", 0))
		return rawBodies(srv)
	}

	// The subject moved, and it moved because the old one never worked: the
	// assistant text rode a synthesized span in spans[], and core parses that
	// array on the normal path and then DISCARDS it -- persistence is gated on
	// hook_trigger plus a pre-existing event row, which this client deliberately
	// never sets. So this case used to assert, in detail, the shape of something
	// that was thrown away on arrival. The text now rides activity_output, which
	// maps to a dedicated column and round-trips.
	t.Run("C24 a turn carries the assistant text on activity_output only with content capture on", func(t *testing.T) {
		const answer = "I refactored the spool and all 11 modules are green."
		bodies := stopThenFlush(t, "s-span", turnTranscript(t), answer, "1")

		var turn string
		for _, b := range bodies {
			if strings.Contains(b, `"event_type":"ActivityCompleted"`) &&
				strings.Contains(b, `"activity_type":"llm_completion"`) {
				turn = b
			}
		}
		if turn == "" {
			t.Fatalf("no completed turn payload was sent; bodies=%v", bodies)
		}
		if !strings.Contains(turn, answer) {
			t.Errorf("the assistant text did not reach the wire: %s", turn)
		}
		if !strings.Contains(turn, `"activity_output":{"content":"`) {
			t.Errorf("the assistant text is not under activity_output.content, which is the "+
				"only field that persists: %s", turn)
		}
		if strings.Contains(turn, `"spans"`) || strings.Contains(turn, `"span_count"`) {
			t.Errorf("a span still ships; the activity IS the span for a model turn: %s", turn)
		}

		// The other half of "only with content capture on".
		for _, b := range stopThenFlush(t, "s-span-off", turnTranscript(t), answer, "0") {
			if strings.Contains(b, answer) {
				t.Errorf("the assistant text egressed with content capture OFF: %s", b)
			}
		}
	})

	t.Run("C25 content_capture:false emits no span and no span_count", func(t *testing.T) {
		const answer = "CANARY-ASSISTANT-TEXT-must-not-egress"
		bodies := stopThenFlush(t, "s-span-off", turnTranscript(t), answer, "0")

		var sawTurn bool
		for _, b := range bodies {
			if strings.Contains(b, `"activity_type":"llm_completion"`) {
				sawTurn = true
			}
			for _, forbidden := range []string{`"spans"`, `"span_count"`, answer} {
				if strings.Contains(b, forbidden) {
					t.Errorf("capture off but %s reached /evaluate: %s", forbidden, b)
				}
			}
		}
		// Without this the case would pass for a client that stopped emitting turns
		// entirely.
		if !sawTurn {
			t.Errorf("no turn events at all with capture off; the gate is on CONTENT, "+
				"not on the turn: %v", bodies)
		}
	})

	t.Run("C26 a secret in the assistant text never reaches /evaluate", func(t *testing.T) {
		os.Unsetenv(envSecretDetection) // default ON
		bodies := stopThenFlush(t, "s-span-secret", turnTranscript(t),
			"here is the key you asked for: AWS_ACCESS_KEY_ID="+awsSecret, "1")

		var turn string
		for _, b := range bodies {
			if strings.Contains(b, `"activity_output":{"content":"`) {
				turn = b
			}
			if strings.Contains(b, awsSecret) {
				t.Errorf("the raw secret reached /evaluate; redaction must run BEFORE "+
					"attachment: %s", b)
			}
		}
		if turn == "" {
			t.Fatal("the assistant text never egressed at all, so the case proves nothing")
		}
		if !strings.Contains(turn, "OPENBOX_REDACTED") {
			t.Errorf("no redaction placeholder where the assistant text landed: %s", turn)
		}
	})

	t.Run("C10 secret in Write body → redact-and-continue", func(t *testing.T) {
		secretCheckOff(t)
		serveVerdict(t, `{"verdict":"allow"}`)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "0")
		t.Setenv(envContentCapture, "0") // egress stays metadata-only
		os.Unsetenv(envSecretDetection)  // default ON
		out := run(t, secretWrite)

		var got preToolUseOutput
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("stdout not valid JSON: %v (%q)", err, out)
		}
		if got.HookSpecificOutput.PermissionDecision != "" {
			t.Errorf("redaction must proceed (no permissionDecision), got %q", got.HookSpecificOutput.PermissionDecision)
		}
		if len(got.HookSpecificOutput.UpdatedInput) == 0 {
			t.Fatalf("expected an updatedInput redaction; stdout=%q", out)
		}
		if strings.Contains(out, privacySecret) {
			t.Errorf("the raw secret must be redacted, not present on stdout: %q", out)
		}
		if !strings.Contains(out, "OPENBOX_REDACTED") {
			t.Errorf("expected the env-var redaction placeholder; got %q", out)
		}
		var ui map[string]any
		_ = json.Unmarshal(got.HookSpecificOutput.UpdatedInput, &ui)
		if ui["file_path"] != "/tmp/config.txt" {
			t.Errorf("file_path must survive reconstruction verbatim, got %v", ui["file_path"])
		}
		data, _ := hookflow.ReadSegments(os.Getenv(envEnforcementFile))
		if !strings.Contains(string(data), `"redacted":true`) {
			t.Errorf("expected redacted:true in the enforcement audit; got %s", data)
		}
		assertNoEgress(t)
	})

	t.Run("environment cannot disable the privacy check", func(t *testing.T) {
		secretCheckOff(t)
		serveVerdict(t, `{"verdict":"allow"}`)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "0")
		t.Setenv(envContentCapture, "0")
		t.Setenv(envSecretDetection, "0")
		out := run(t, secretWrite)
		if !strings.Contains(out, "updatedInput") || !strings.Contains(out, "OPENBOX_REDACTED") || strings.Contains(out, privacySecret) {
			t.Fatalf("expected redacted write, got %q", out)
		}
		assertNoEgress(t)
	})

	t.Run("C11 secret detection OFF → no redaction (opt-out)", func(t *testing.T) {
		secretCheckOff(t)
		serveVerdict(t, `{"verdict":"allow"}`)
		t.Setenv(envEnforce, "1")
		t.Setenv(envFailClosed, "0")
		t.Setenv(envContentCapture, "0")
		devconfigtest.ConfirmSecretDetectionOff(t) // explicit opt-out
		if out := run(t, secretWrite); !conformance.ContextOnlyToolAllow(out) {
			t.Errorf("with detection off + content-capture off the proceed path must carry only the ALLOW reason; got %q", out)
		}
		assertNoEgress(t)
	})
}

// ── Session-halt conformance (plan 260818-1714)
// ──────────────────────────────
func TestSessionHaltConformance(t *testing.T) {
	isolateConfig(t)
	t.Setenv(envAgentID, testAgentID)
	t.Setenv("OPENBOX_SPOOL_DIR", t.TempDir())
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	t.Setenv(envEnforcementFile, filepath.Join(t.TempDir(), "enf.jsonl"))
	t.Setenv(envContentCapture, "0")
	t.Setenv(envEnforce, "1")
	t.Setenv(envFailClosed, "0")

	run := func(t *testing.T, hook, payload string) string {
		t.Helper()
		var stdout bytes.Buffer
		RunHook(hook, strings.NewReader(payload), &stdout, log.New(io.Discard, "", 0))
		return stdout.String()
	}
	toolPayload := func(sid, cmd string) string {
		return `{"hook_event_name":"PreToolUse","session_id":"` + sid + `","cwd":"/tmp","tool_name":"Bash","tool_input":{"command":"` + cmd + `"}}`
	}
	promptPayload := func(sid, text string) string {
		return `{"hook_event_name":"UserPromptSubmit","session_id":"` + sid + `","cwd":"/tmp","prompt":"` + text + `"}`
	}
	parseToolOut := func(t *testing.T, out string) preToolUseOutput {
		t.Helper()
		var got preToolUseOutput
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("stdout is not valid PreToolUse JSON: %v (%q)", err, out)
		}
		return got
	}
	parsePromptOut := func(t *testing.T, out string) userPromptSubmitOutput {
		t.Helper()
		var got userPromptSubmitOutput
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("stdout is not valid UserPromptSubmit JSON: %v (%q)", err, out)
		}
		return got
	}
	stopped := func(c *bool) bool { return c != nil && !*c }

	t.Run("C27 tool HALT denies, stops the session, and latches", func(t *testing.T) {
		t.Setenv("OPENBOX_HALT_DIR", t.TempDir())
		url, hits := serveEvaluate(t, `{"verdict":"halt","reason":"org kill switch","policy_id":"halt-pol"}`, 200, 0)
		evalCreds(t, url)

		got := parseToolOut(t, run(t, "PreToolUse", toolPayload("halt-s1", "echo one")))
		if !stopped(got.Continue) || got.HookSpecificOutput.PermissionDecision != ccDecisionDeny {
			t.Fatalf("HALT render = %+v, want continue:false + permissionDecision deny", got)
		}
		if !strings.Contains(got.StopReason, "org kill switch") || !strings.Contains(got.StopReason, "halt-pol") {
			t.Errorf("stopReason %q must carry the policy reason and id", got.StopReason)
		}
		if _, halted := hookflow.SessionHalted("halt-s1"); !halted {
			t.Fatal("the session must be latched after an emitted session halt")
		}

		before := hits.V3EvaluateAttempts()
		got2 := parseToolOut(t, run(t, "PreToolUse", toolPayload("halt-s1", "echo two")))
		if !stopped(got2.Continue) || got2.HookSpecificOutput.PermissionDecision != ccDecisionDeny {
			t.Errorf("latched PreToolUse render = %+v, want continue:false + deny", got2)
		}
		gotP := parsePromptOut(t, run(t, "UserPromptSubmit", promptPayload("halt-s1", "carry on")))
		if !stopped(gotP.Continue) || gotP.Decision != ccPromptDecisionBlock {
			t.Errorf("latched UserPromptSubmit render = %+v, want continue:false + decision:block", gotP)
		}
		if after := hits.V3EvaluateAttempts(); after != before {
			t.Errorf("latched session made %d further /evaluate calls, want 0; the latch is the decided state", after-before)
		}

		enf, err := hookflow.ReadSegments(os.Getenv(envEnforcementFile))
		if err != nil {
			t.Fatalf("read enforcement sink: %v", err)
		}
		if !strings.Contains(string(enf), `"source":"evaluate"`) || !strings.Contains(string(enf), `"source":"session-halt"`) {
			t.Errorf("enforcement sink must carry both the evaluate HALT and the session-halt replays: %s", enf)
		}
		if !strings.Contains(string(enf), `"applied_decision":"halt"`) {
			t.Errorf("enforcement sink must record the applied session stop: %s", enf)
		}
	})

	t.Run("C28 prompt HALT blocks the prompt and stops the session", func(t *testing.T) {
		t.Setenv("OPENBOX_HALT_DIR", t.TempDir())
		url, _ := serveEvaluate(t, `{"verdict":"halt","reason":"prompt policy","policy_id":"p-halt"}`, 200, 0)
		evalCreds(t, url)

		got := parsePromptOut(t, run(t, "UserPromptSubmit", promptPayload("halt-s2", "please do the thing")))
		if got.Decision != ccPromptDecisionBlock || !stopped(got.Continue) || got.StopReason == "" {
			t.Fatalf("prompt HALT render = %+v, want decision:block + continue:false + stopReason", got)
		}
		if !strings.Contains(got.Reason, "prompt policy") || !strings.Contains(got.Reason, "p-halt") {
			t.Errorf("reason %q must carry the policy reason and id", got.Reason)
		}
		if strings.Contains(got.Reason, "please do the thing") {
			t.Errorf("reason leaked the prompt text (INV-2): %q", got.Reason)
		}
		if _, halted := hookflow.SessionHalted("halt-s2"); !halted {
			t.Error("the session must be latched after a prompt HALT")
		}
		enf, _ := hookflow.ReadSegments(os.Getenv(envEnforcementFile))
		if !strings.Contains(string(enf), `"tool_kind":"prompt"`) {
			t.Errorf("enforcement sink must record the prompt gate under its own kind: %s", enf)
		}
	})

	t.Run("C29 prompt BLOCK blocks only that prompt", func(t *testing.T) {
		t.Setenv("OPENBOX_HALT_DIR", t.TempDir())
		url, hits := serveEvaluate(t, `{"verdict":"block","reason":"off-scope prompt","policy_id":"p-block"}`, 200, 0)
		evalCreds(t, url)

		got := parsePromptOut(t, run(t, "UserPromptSubmit", promptPayload("halt-s3", "first ask")))
		if got.Decision != ccPromptDecisionBlock {
			t.Fatalf("prompt BLOCK render = %+v, want decision:block", got)
		}
		if got.Continue != nil {
			t.Errorf("a BLOCK must not stop the session: %+v", got)
		}
		if _, halted := hookflow.SessionHalted("halt-s3"); halted {
			t.Error("a BLOCK must not latch the session")
		}
		before := hits.V3EvaluateAttempts()
		_ = run(t, "UserPromptSubmit", promptPayload("halt-s3", "second ask"))
		if after := hits.V3EvaluateAttempts(); after != before+1 {
			t.Errorf("un-latched session made %d further calls, want exactly 1", after-before)
		}
	})

	t.Run("C30 prompt ALLOW writes nothing", func(t *testing.T) {
		t.Setenv("OPENBOX_HALT_DIR", t.TempDir())
		// The earlier subtests' sessions share this checkout, so Multiplayer
		// would add its peer note; this case is about the verdict alone.
		t.Setenv("OPENBOX_MULTIPLAYER", "0")
		url, _ := serveEvaluate(t, `{"verdict":"allow"}`, 200, 0)
		evalCreds(t, url)
		if out := run(t, "UserPromptSubmit", promptPayload("halt-s4", "benign ask")); strings.TrimSpace(out) != "" {
			t.Errorf("an allowed prompt must be byte-identical to observe (empty stdout); got %q", out)
		}
	})

	t.Run("C31 fail-closed synthesized HALT stays per-call: no stop, no latch", func(t *testing.T) {
		t.Setenv("OPENBOX_HALT_DIR", t.TempDir())
		t.Setenv(envFailClosed, "1")
		got := parseToolOut(t, run(t, "PreToolUse", toolPayload("halt-s5", "echo blocked")))
		if got.HookSpecificOutput.PermissionDecision != ccDecisionDeny {
			t.Fatalf("fail-closed render = %+v, want a plain deny", got)
		}
		if got.Continue != nil {
			t.Errorf("a synthesized HALT must not stop the session: %+v", got)
		}
		if _, halted := hookflow.SessionHalted("halt-s5"); halted {
			t.Error("a synthesized HALT must not latch the session")
		}
	})
}
