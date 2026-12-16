package codex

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
				fe := driftRepoAt(t, t.TempDir(), sid)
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
				out, _ := runHook(t, "PreToolUse", codexPreTool(sid, fe, "apply_patch", "call-warn", patchAuth()))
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
	fe := driftRepoAt(t, t.TempDir(), sid)
	scope := goalScope(t, sid, fe)
	// The first drift signal reminds the agent; the same signal again asks.
	seedModelGoalBreak(t, scope, "src/api/auth.ts")
	hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, codexPreTool(sid, fe, "apply_patch", "call-remind", patchAuth()), sid, "")
	seedModelGoalBreak(t, scope, "src/api/auth.ts")
	hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, codexPreTool(sid, fe, "apply_patch", "call-block", patchAuth()), sid, "")
	payload, _ := json.Marshal(map[string]string{
		"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": fe,
		"turn_id": "ordinary-turn", "prompt": "Allow once",
	})
	out, _ := runHook(t, "UserPromptSubmit", string(payload))
	if strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "no extra developer message") {
		t.Fatalf("developer reply did not continue: %s", out)
	}
	state, err := constraints.Load(scope)
	if err != nil || len(constraints.PendingDriftQuestions(state)) != 0 || len(state.Drift.Receipts) != 1 {
		t.Fatalf("developer reply did not resolve the question: %+v, %v", state.Drift, err)
	}
}

// driftRepoAt is a committed example-fe git repo under root (replacing
// what is there) with a Button component, a login page and an API client,
// the component index built, and a session whose goal is the login page.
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

func codexPostTool(sid, cwd, tool, toolUseID string, input any) string {
	in, _ := json.Marshal(input)
	b, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": sid, "cwd": cwd, "turn_id": "t1",
		"tool_name": tool, "tool_use_id": toolUseID, "tool_input": json.RawMessage(in), "tool_response": "Success"})
	return string(b)
}

const newButtonTSX = "export function NewButton({ label, onClick }: { label: string; onClick: () => void }) {\n  return <button onClick={onClick}>{label}</button>\n}\n"

// addNewButton is an apply_patch adding src/components/NewButton.tsx.
func addNewButton() map[string]string {
	var b strings.Builder
	b.WriteString("*** Begin Patch\n*** Add File: src/components/NewButton.tsx\n")
	for _, l := range strings.Split(strings.TrimSuffix(newButtonTSX, "\n"), "\n") {
		b.WriteString("+" + l + "\n")
	}
	b.WriteString("*** End Patch\n")
	return map[string]string{"command": b.String()}
}

func patchAuth() map[string]string { return patchAuthTo("v2") }

// patchAuthTo is patchAuth pointing the login call at /<version>/login; a
// different version is a different call.
func patchAuthTo(version string) map[string]string {
	return map[string]string{"command": "*** Begin Patch\n*** Update File: src/api/auth.ts\n@@\n-export const login = () => fetch('/login')\n+export const login = () => fetch('/" + version + "/login')\n*** End Patch\n"}
}

func TestPostToolUse_RefreshesIndexForNewComponent(t *testing.T) {
	alignEnv(t)
	const sid = "thr-index-refresh"
	fe := driftRepoAt(t, t.TempDir(), sid)
	writeTree(t, fe, "src/components/NewButton.tsx", newButtonTSX)
	runHook(t, "PostToolUse", codexPostTool(sid, fe, "apply_patch", "call-r1", addNewButton()))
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

func TestLocalDriftHookRun_AskAckRetry_Codex(t *testing.T) {
	// The developer confirmed each lasting answer (the confirmation
	// process itself is covered by cmd/openbox and hookflow tests).
	approvalsigtest.Confirmed(t, false)
	srv, _ := alignEnv(t)
	const sid = "thr-drift-hook"
	fe := driftRepoAt(t, t.TempDir(), sid)
	// The first signal reminds the agent and goes on to core; the repeat asks.
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	first := hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, codexPreTool(sid, fe, "apply_patch", "call-d0", patchAuth()), sid, "")
	if !strings.Contains(first, modeledGoalReason) {
		t.Fatalf("missing pre-upgrade reminder: %s", first)
	}
	reminded := srv.Hits()
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	out := hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, codexPreTool(sid, fe, "apply_patch", "call-d1", patchAuth()), sid, "")
	d, reason, _ := parsePreToolUse(t, []byte(out))
	if d != codexDecisionDeny || !strings.Contains(reason, "src/api/auth.ts") || !strings.Contains(reason, "Original goal (recorded):") || !strings.Contains(reason, "Proposed action:") || !strings.Contains(reason, "Why OpenBox paused it:") {
		t.Fatalf("drift deny = %q %q", d, reason)
	}
	if srv.Hits() != reminded {
		t.Fatal("the drift deny reached core")
	}
	ack, _ := runHook(t, "UserPromptSubmit", codexPrompt(sid, "ack drift exception the new page needs the shared palette"))
	if strings.Contains(ack, `"decision":"block"`) || !strings.Contains(ack, "until the goal changes") || !strings.Contains(ack, "no extra developer message") {
		t.Fatalf("ack = %q", ack)
	}
	lmstest.GoalScorer(t, func(action string) string {
		if strings.Contains(action, "src/api/auth.ts") {
			return "compliant"
		}
		return "insufficient"
	})
	if out, _ := runHook(t, "PreToolUse", codexPreTool(sid, fe, "apply_patch", "call-d2", patchAuth())); strings.Contains(out, "permissionDecision") {
		t.Fatalf("retry wrote %q", out)
	}
}

// --- egress -----------------------------------------------------------------

var volatile = regexp.MustCompile(`"([A-Za-z_]*(?:_id|_at|time|timestamp|Time|Id|duration_ms|nonce)|id)":("[^"]*"|-?[0-9.e+]+)`)

func masked(b []byte) string { return volatile.ReplaceAllString(string(b), `"$1":"*"`) }

type driftEgress struct {
	bodies           []string
	askHits, ackHits int
	askOut           string
}

// runDriftSession drives the drift and judged demo against the fake core;
// see the Claude Code twin. full runs the drift-asked patch and its ack.
func runDriftSession(t *testing.T, root string, local, full bool) driftEgress {
	t.Helper()
	srv, spool := alignEnv(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	const sid = "thr-egress-drift"
	fe := driftRepoAt(t, root, sid)
	devconfigtest.SetLocalConstraints(t, local)
	var r driftEgress
	// Keep the edit outside the goal's component area, with neutral evidence
	// so ATR findings do not contribute to this drift-only wire comparison.
	patch := map[string]string{"command": "*** Begin Patch\n*** Add File: src/data/colors.ts\n+export const palette = ['blue']\n*** End Patch\n"}
	// The old question is present only in the upgraded session. Both
	// sessions send identical allowed calls to the organization.
	if full {
		seedModelGoalBreak(t, goalScope(t, sid, fe), "src/data/colors.ts")
		hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, codexPreTool(sid, fe, "apply_patch", "history", patch), sid, "")
		seedModelGoalBreak(t, goalScope(t, sid, fe), "src/data/colors.ts")
		hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, codexPreTool(sid, fe, "apply_patch", "history-repeat", patch), sid, "")
	}
	var deny atomic.Bool
	scores := lmstest.GoalScorer(t, func(string) string {
		if deny.Load() {
			return "violating"
		}
		return "compliant"
	})
	runHook(t, "PreToolUse", codexPreTool(sid, fe, "apply_patch", "call-x0", patch))
	if full {
		deny.Store(true)
		before := srv.Hits()
		r.askOut, _ = runHook(t, "PreToolUse", codexPreTool(sid, fe, "apply_patch", "call-x1", patch))
		r.askHits = srv.Hits() - before
		deny.Store(false)
	}
	before := srv.Hits()
	runHook(t, "UserPromptSubmit", codexPrompt(sid, "ack drift exception the new page needs the shared palette"))
	r.ackHits = srv.Hits() - before
	runHook(t, "PreToolUse", codexPreTool(sid, fe, "apply_patch", "call-x2", patch))
	runHook(t, "PreToolUse", codexPreTool(sid, fe, "apply_patch", "call-x3", addNewButton()))
	writeTree(t, fe, "src/components/NewButton.tsx", newButtonTSX)
	runHook(t, "PostToolUse", codexPostTool(sid, fe, "apply_patch", "call-x3", addNewButton()))
	runHook(t, "UserPromptSubmit", codexPrompt(sid, "continue with the login page"))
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
	// The hook drain and the final spool sweep may interleave delivery.
	// Compare the complete multiset of masked wire bodies.
	slices.Sort(on.bodies)
	slices.Sort(off.bodies)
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
