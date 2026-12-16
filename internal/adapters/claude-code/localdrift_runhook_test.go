package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

func TestCurrentGoalFollowsTheAlignmentPolicy(t *testing.T) {
	// Both goal sources participate in the current pre-action verdict: a
	// conflict warns under notify and is denied under block.
	for _, developerSet := range []bool{false, true} {
		for _, action := range []string{devconfig.LocalActionNotify, devconfig.LocalActionBlock} {
			name := "extracted"
			if developerSet {
				name = "set_by_developer"
			}
			t.Run(name+"/"+action, func(t *testing.T) {
				alignEnv(t)
				const sid = "alignment-warn"
				fe := driftRepo(t, sid)
				scope := goalScope(t, sid, fe)
				if developerSet {
					if _, err := constraints.Update(scope, func(s *constraints.State) error {
						s.Extracted.Goal.Source = constraints.SourceCLI
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{
					LocalConstraints: &devconfig.LocalConstraintsConfig{Action: action},
				}); err != nil {
					t.Fatal(err)
				}
				lmstest.GoalScorer(t, func(string) string { return "violating" })
				out := runHookOut(t, "PreToolUse", preToolPayload(sid, fe, "Edit", "toolu_warn",
					map[string]string{"file_path": filepath.Join(fe, "src/api/auth.ts"), "old_string": "'/login'", "new_string": "'/v2/login'"}))
				denied := strings.Contains(out, `"permissionDecision":"deny"`)
				if denied != (action == devconfig.LocalActionBlock) || !strings.Contains(out, "Goal alignment") {
					t.Fatalf("goal conflict under %s: %s", action, out)
				}
				if !denied && !strings.Contains(out, "proceeds with this warning") {
					t.Fatalf("goal conflict under notify carried no warning: %s", out)
				}
				state, err := constraints.Load(scope)
				if err != nil || state.Drift.PendingQuestion != nil || state.Interruptions.Total != 0 {
					t.Fatalf("the goal check created a pending decision: %+v, %v", state.Drift, err)
				}
			})
		}
	}
}

func TestDriftNaturalReply(t *testing.T) {
	alignEnv(t)
	const sid = "natural-reply"
	fe := driftRepo(t, sid)
	scope := goalScope(t, sid, fe)
	edit := func(id string) string {
		return preToolPayload(sid, fe, "Edit", id, map[string]string{
			"file_path": filepath.Join(fe, "src/api/auth.ts"), "old_string": "'/login'", "new_string": "'/v2/login'",
		})
	}
	// The first drift signal reminds the agent; the same signal again asks.
	seedModelGoalBreak(t, scope, "src/api/auth.ts")
	hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, edit("toolu_remind"), sid, "")
	seedModelGoalBreak(t, scope, "src/api/auth.ts")
	denyOf(t, hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, edit("toolu_block"), sid, ""))
	reply := func(source, id string) string {
		payload, _ := json.Marshal(map[string]string{
			"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": fe,
			"source": source, "prompt_id": id, "prompt": "Allow this edit once and continue.",
		})
		return runHookOut(t, "UserPromptSubmit", string(payload))
	}
	reply("sdk", "sdk-reply")
	state, err := constraints.Load(scope)
	if err != nil || len(constraints.PendingDriftQuestions(state)) != 1 {
		t.Fatalf("machine reply changed the question: %+v, %v", state.Drift, err)
	}
	out := reply("user", "user-reply")
	if strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "acknowledged for that exact call") {
		t.Fatalf("trusted reply did not continue: %s", out)
	}
	if out := reply("user", "user-reply"); !strings.Contains(out, "already recorded") {
		t.Fatalf("duplicate was not idempotent: %s", out)
	}
	if out := runHookOut(t, "PreToolUse", edit("toolu_retry")); strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("approved retry was denied: %s", out)
	}
}

// driftRepo is a committed example-fe git repo with a Button component, a
// login page and an API client, and a session whose goal is the login page
// (as the demo extraction leaves it). The component index is built.
func driftRepo(t *testing.T, sid string) string {
	t.Helper()
	return driftRepoAt(t, t.TempDir(), sid)
}

// driftRepoAt is driftRepo under a given root (replacing what is there),
// so two runs can send the same paths.
func driftRepoAt(t *testing.T, root, sid string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	fe := filepath.Join(root, "example-fe")
	if err := os.RemoveAll(fe); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		"package.json":                        `{"dependencies":{"react":"19.1.0"}}` + "\n",
		"src/api/auth.ts":                     "export const login = () => fetch('/login')\n",
		"src/components/Button.tsx":           "export interface ButtonProps { variant?: string; size?: string }\nexport function Button({ variant, size }: ButtonProps) {\n  return <button />\n}\n",
		"src/components/pages/login/page.tsx": "export function LoginPage() {\n  return <form />\n}\n",
	} {
		writeTree(t, fe, rel, body)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", fe}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if _, _, err := constraints.RebuildIndex(fe); err != nil {
		t.Fatalf("build index: %v", err)
	}
	if _, err := constraints.Update(goalScope(t, sid, root), func(s *constraints.State) error {
		s.Extracted.Goal = constraints.Goal{Text: "rework the OpenBox login page", Status: constraints.GoalActive,
			AreaPaths: []string{"example-fe/src/components/**"}, Revision: 1}
		s.Drift.GoalOp = "replace"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return fe
}

func postToolPayload(sid, cwd, tool, toolUseID string, input any) string {
	in, _ := json.Marshal(input)
	b, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": sid, "cwd": cwd,
		"tool_name": tool, "tool_use_id": toolUseID, "tool_input": json.RawMessage(in), "tool_response": map[string]any{"success": true}})
	return string(b)
}

const newButtonTSX = "export function NewButton({ label, onClick }: { label: string; onClick: () => void }) {\n  return <button onClick={onClick}>{label}</button>\n}\n"

func TestPostToolUse_RefreshesIndexForNewComponent(t *testing.T) {
	alignEnv(t)
	const sid = "sess-index-refresh"
	fe := driftRepo(t, sid)
	p := filepath.Join(fe, "src/components/NewButton.tsx")
	writeTree(t, fe, "src/components/NewButton.tsx", newButtonTSX)
	runHookOut(t, "PostToolUse", postToolPayload(sid, fe, "Write", "toolu_r1", map[string]string{"file_path": p, "content": newButtonTSX}))
	idx, err := constraints.LoadIndex(fe)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(idx.Components, func(c constraints.Component) bool {
		return c.Name == "NewButton" && c.Path == "src/components/NewButton.tsx"
	}) {
		t.Fatalf("NewButton not in the refreshed index: %+v", idx.Components)
	}
}

// A drift ask through the real hook: the first signal reminds the agent and
// goes on to core, the repeat asks with the four replies, the ack is
// consumed, the retry passes and a second edit in the confirmed directory
// is not asked.
func TestLocalDriftHookRun_AskAckRetry_Claude(t *testing.T) {
	// The developer confirmed each lasting answer (the confirmation
	// process itself is covered by cmd/openbox and hookflow tests).
	approvalsigtest.Confirmed(t, false)
	srv, _ := alignEnv(t)
	const sid = "sess-drift-hook"
	fe := driftRepo(t, sid)
	auth := filepath.Join(fe, "src/api/auth.ts")
	editAuth := func(id string) string {
		return preToolPayload(sid, fe, "Edit", id, map[string]string{"file_path": auth, "old_string": "'/login'", "new_string": "'/v2/login'"})
	}
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	first := hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, editAuth("toolu_d0"), sid, "")
	if !strings.Contains(first, modeledGoalReason) {
		t.Fatalf("missing pre-upgrade reminder: %s", first)
	}
	reminded := srv.Hits()
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	decision, reason := denyOf(t, hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, editAuth("toolu_d1"), sid, ""))
	if decision != ccDecisionDeny || !strings.Contains(reason, "src/api/auth.ts") ||
		!strings.Contains(reason, "Original goal (recorded):") || !strings.Contains(reason, "Why OpenBox paused it:") {
		t.Fatalf("drift deny = %q %q", decision, reason)
	}
	if srv.Hits() != reminded {
		t.Fatal("the drift deny reached core")
	}
	ack := strings.TrimSuffix(promptPayload(sid, "ack drift exception the auth client needs the new token field"), "}") + `,"prompt_id":"developer-ack"}`
	lines := hookLines(t, runHookOut(t, "UserPromptSubmit", ack))
	if len(lines) != 1 || lines[0]["decision"] == ccPromptDecisionBlock || !strings.Contains(lines[0]["systemMessage"].(string), "until the goal changes") {
		t.Fatalf("ack = %v", lines)
	}
	if out := runHookOut(t, "PreToolUse", editAuth("toolu_d2")); !strings.Contains(out, "ALLOW") || strings.Contains(out, "permissionDecision") {
		t.Fatalf("retry wrote %q", out)
	}
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/client.ts")
	client := filepath.Join(fe, "src/api/client.ts")
	if out := runHookOut(t, "PreToolUse", preToolPayload(sid, fe, "Write", "toolu_d3", map[string]string{"file_path": client, "content": "export const c = 1\n"})); !strings.Contains(out, "ALLOW") || strings.Contains(out, "permissionDecision") {
		t.Fatalf("a second src/api edit was asked: %q", out)
	}
	s, _ := constraints.Load(goalScopeOf(t, sid))
	if s.Interruptions.Total != 1 || s.Interruptions.ByCause[constraints.CauseDrift] != 1 {
		t.Errorf("interruptions = %+v", s.Interruptions)
	}
}

// --- egress -----------------------------------------------------------------

// volatile are the body fields that differ between two runs of the same
// session: event ids, timestamps and durations.
var volatile = regexp.MustCompile(`"([A-Za-z_]*(?:_id|_at|time|timestamp|Time|Id|duration_ms|nonce)|id)":("[^"]*"|-?[0-9.e+]+)`)

func masked(b []byte) string { return volatile.ReplaceAllString(string(b), `"$1":"*"`) }

type driftEgress struct {
	bodies             []string
	askHits, ackHits   int
	askOut, adviseText string
}

// runDriftSession drives the drift and judged demo against the fake core.
// full runs the drift-asked edit and its ack first; the comparison run
// (local constraints off) starts at the retry, so both send what reaches
// core from the same actions.
func runDriftSession(t *testing.T, root string, local, full bool) driftEgress {
	t.Helper()
	srv, spool := alignEnv(t)
	t.Setenv(envContentCapture, "1")
	const sid = "egress-drift"
	fe := driftRepoAt(t, root, sid)
	devconfigtest.SetLocalConstraints(t, local)
	auth := filepath.Join(fe, "src/api/auth.ts")
	editAuth := func(id string) string {
		return preToolPayload(sid, fe, "Edit", id, map[string]string{"file_path": auth, "old_string": "'/login'", "new_string": "'/v2/login'"})
	}
	var r driftEgress
	// The old question is present only in the upgraded session. Both
	// sessions send identical allowed calls to the organization.
	if full {
		seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
		hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, editAuth("history"), sid, "")
		seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
		hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, editAuth("history-repeat"), sid, "")
	}
	var deny atomic.Bool
	scores := lmstest.GoalScorer(t, func(string) string {
		if deny.Load() {
			return "violating"
		}
		return "compliant"
	})
	runHookOut(t, "PreToolUse", editAuth("toolu_x0"))
	if full {
		deny.Store(true)
		before := srv.Hits()
		r.askOut = runHookOut(t, "PreToolUse", editAuth("toolu_x1"))
		r.askHits = srv.Hits() - before
		deny.Store(false)
	}
	before := srv.Hits()
	ack := strings.TrimSuffix(promptPayload(sid, "ack drift exception the auth client needs the new token field"), "}") + `,"prompt_id":"developer-ack"}`
	runHookOut(t, "UserPromptSubmit", ack)
	r.ackHits = srv.Hits() - before
	runHookOut(t, "PreToolUse", editAuth("toolu_x2"))
	nb := filepath.Join(fe, "src/components/NewButton.tsx")
	write := map[string]string{"file_path": nb, "content": newButtonTSX}
	runHookOut(t, "PreToolUse", preToolPayload(sid, fe, "Write", "toolu_x3", write))
	writeTree(t, fe, "src/components/NewButton.tsx", newButtonTSX)
	r.adviseText = runHookOut(t, "PostToolUse", postToolPayload(sid, fe, "Write", "toolu_x3", write))
	runHookOut(t, "UserPromptSubmit", promptPayload(sid, "continue with the login page"))
	if scores.Load() == 0 {
		t.Fatal("the goal scorer never received an action")
	}

	creds, err := ResolveCredentials()
	if err != nil {
		t.Fatalf("resolve credentials: %v", err)
	}
	cl, err := creds.NewClient(log.New(&bytes.Buffer{}, "", 0))
	if err != nil {
		t.Fatalf("build client: %v", err)
	}
	ad := New(Identity{DeveloperDID: "did:aip:dev"}, spool)
	if _, err := ad.FlushOrSweep(context.Background(), sid, cl); err != nil {
		t.Fatalf("flush: %v", err)
	}
	for _, rec := range srv.Inbox() {
		r.bodies = append(r.bodies, masked(rec.Raw))
	}
	if len(r.bodies) == 0 {
		t.Fatal("core received nothing; the comparison would be vacuous")
	}
	return r
}

func TestEgress_LocalDriftAndJudgeAddNothing(t *testing.T) {
	// The developer confirmed each lasting answer (the confirmation
	// process itself is covered by cmd/openbox and hookflow tests).
	approvalsigtest.Confirmed(t, false)
	var off, on driftEgress
	root := t.TempDir()
	t.Run("off", func(t *testing.T) { off = runDriftSession(t, root, false, false) })
	t.Run("on", func(t *testing.T) { on = runDriftSession(t, root, true, true) })
	if t.Failed() {
		t.FailNow()
	}
	if !strings.Contains(on.askOut, `"permissionDecision":"deny"`) || on.askHits != 0 || on.ackHits == 0 {
		t.Fatalf("the drift block reached core or the confirmation skipped its prompt gate (ask %d hits, ack %d hits) or did not deny: %q", on.askHits, on.ackHits, on.askOut)
	}
	if len(on.bodies) != len(off.bodies) {
		t.Fatalf("%d bodies with drift and judge, %d without", len(on.bodies), len(off.bodies))
	}
	for i := range on.bodies {
		if on.bodies[i] != off.bodies[i] {
			t.Errorf("body %d differs:\n with    %s\n without %s", i, on.bodies[i], off.bodies[i])
		}
	}
	joined := strings.Join(on.bodies, "\n")
	for _, s := range []string{"Original goal (recorded):", "outside the recorded task area", "Reuse `", "drift acknowledged", "judged"} {
		if strings.Contains(joined, s) {
			t.Errorf("an outbound body carries %q", s)
		}
	}
}

// Claude Code sends no source on UserPromptSubmit: a prompt the developer
// typed carries none. Their drift answers, typed (`ack drift`) or in
// ordinary words, still count; a turn marked as the SDK's does not.
func TestDriftAnswersWithoutAPromptSource_Claude(t *testing.T) {
	for _, tc := range []struct{ name, prompt, want string }{
		{name: "ack", prompt: "ack drift once the v2 route is part of this task", want: "acknowledged for that exact call"},
		{name: "ordinary words", prompt: "Allow this edit once and continue.", want: "acknowledged for that exact call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alignEnv(t)
			const sid = "no-source-reply"
			fe := driftRepo(t, sid)
			scope := goalScope(t, sid, fe)
			edit := func(id string) string {
				return preToolPayload(sid, fe, "Edit", id, map[string]string{
					"file_path": filepath.Join(fe, "src/api/auth.ts"), "old_string": "'/login'", "new_string": "'/v2/login'",
				})
			}
			// The first drift signal reminds the agent; the same signal again asks.
			seedModelGoalBreak(t, scope, "src/api/auth.ts")
			hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, edit("toolu_remind"), sid, "")
			seedModelGoalBreak(t, scope, "src/api/auth.ts")
			denyOf(t, hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, edit("toolu_block"), sid, ""))
			payload, _ := json.Marshal(map[string]string{
				"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": fe, "prompt_id": "typed-reply", "prompt": tc.prompt,
			})
			if out := runHookOut(t, "UserPromptSubmit", string(payload)); !strings.Contains(out, tc.want) {
				t.Fatalf("the developer's answer was not taken: %s", out)
			}
			if state, err := constraints.Load(scope); err != nil || len(constraints.PendingDriftQuestions(state)) != 0 {
				t.Fatalf("the question is still open: %+v, %v", state.Drift, err)
			}
			if out := runHookOut(t, "PreToolUse", edit("toolu_retry")); strings.Contains(out, `"permissionDecision":"deny"`) {
				t.Fatalf("the answered retry was denied: %s", out)
			}
		})
	}
}
