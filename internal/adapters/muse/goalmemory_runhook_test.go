package muse

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// goalEnv is a Muse hook environment with an allowing core and local
// constraints on in block mode.
func goalEnv(t *testing.T) *fakecore.Server {
	t.Helper()
	setHookEnv(t)
	f := serveCore(t, fakecore.Script{Default: allowJSON})
	t.Setenv(devconfig.EnvLocalConstraints, "1")
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	return f
}

// goalRepo is a committed git repo with a login page and an API client,
// and a session whose goal covers only the login page. It returns the
// repo, which is also the session's cwd.
func goalRepo(t *testing.T, sid string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		"src/api/auth.ts":     "export const login = () => fetch('/login')\n",
		"src/login/page.tsx":  "export function LoginPage() {\n  return <form />\n}\n",
		"src/login/README.md": "login\n",
		"package.json":        "{}\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if _, err := constraints.Update(museScope(t, sid, root), func(s *constraints.State) error {
		s.Extracted.Goal = constraints.Goal{Text: "rework the login page", Status: constraints.GoalActive,
			Source: constraints.SourceExtracted, AreaPaths: []string{"src/login/**"}, Revision: 1}
		s.Drift.GoalOp = "replace"
		constraints.AddConstraint(s, "do not change the API client", constraints.SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return root
}

func museScope(t testing.TB, sid, dir string) constraints.Scope {
	t.Helper()
	s, err := hookflow.GoalScopeFor(provider, sid, dir)
	if err != nil {
		t.Fatalf("goal scope for %s in %s: %v", sid, dir, err)
	}
	return s
}

// payload is a Muse hook payload with the common keys and extra.
func payload(hook, sid, cwd string, extra map[string]any) string {
	m := map[string]any{"hook_event_name": hook, "session_id": sid, "cwd": cwd, "transcript_path": nil,
		"model": "unknown", "permission_mode": "default"}
	if hook != string(HookSessionStart) && hook != string(HookSessionEnd) {
		m["turn_id"] = "turn-0001"
	}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func editAuth(sid, cwd, callID, replace string) string {
	return payload("PreToolUse", sid, cwd, map[string]any{"tool_name": "edit_file", "tool_use_id": callID,
		"tool_input": map[string]string{"path": "src/api/auth.ts", "find": "fetch('/login')", "replace": replace}})
}

// contextOf reads stdout as Muse's one context line for hook and returns its
// additionalContext; the line must fit Muse's output cap.
func contextOf(t *testing.T, hook, out string) string {
	t.Helper()
	if len(out) >= maxStdoutBytes || strings.Count(out, "\n") != 1 {
		t.Fatalf("%s: %d bytes, %d lines: %q", hook, len(out), strings.Count(out, "\n"), out)
	}
	var line struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
		SystemMessage string `json:"systemMessage"`
	}
	if err := json.Unmarshal([]byte(out), &line); err != nil || line.HookSpecificOutput.HookEventName != hook {
		t.Fatalf("%s: not a context line: %v %q", hook, err, out)
	}
	if len(line.SystemMessage) > maxSystemMessageBytes {
		t.Fatalf("%s: systemMessage of %d bytes", hook, len(line.SystemMessage))
	}
	return line.HookSpecificOutput.AdditionalContext
}

func toldTheGoal(t *testing.T, hook, ctx string) {
	t.Helper()
	for _, want := range []string{"rework the login page", "do not change the API client"} {
		if !strings.Contains(ctx, want) {
			t.Fatalf("%s context lacks %q: %q", hook, want, ctx)
		}
	}
}

// toolAnswer reads a PreToolUse deny line and returns its reason.
func denyReasonOf(t *testing.T, out string) string {
	t.Helper()
	var line struct {
		HookSpecificOutput map[string]any `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &line); err != nil || line.HookSpecificOutput["permissionDecision"] != "deny" {
		t.Fatalf("not a deny: %q", out)
	}
	if _, ok := line.HookSpecificOutput["additionalContext"]; ok {
		t.Fatalf("a Muse PreToolUse answer carried additionalContext: %q", out)
	}
	r, _ := line.HookSpecificOutput["permissionDecisionReason"].(string)
	return r
}

// Session start, a resume and a subagent start re-tell the goal and the
// constraints as context, which the probe showed Muse puts in the model's
// request.
func TestMuseSessionStartRetellsTheGoal(t *testing.T) {
	goalEnv(t)
	for _, source := range []string{"startup", "resume"} {
		sid := "sess-start-" + source
		root := goalRepo(t, sid)
		out, _ := runHook(t, "SessionStart", payload("SessionStart", sid, root, map[string]any{"source": source}))
		toldTheGoal(t, "SessionStart", contextOf(t, "SessionStart", out))
	}
}

// A resume that sends no SessionStart (the session's first hook after its
// end is the prompt) re-tells on that prompt; the prompt is queued for
// extraction either way.
func TestMuseFirstPromptOfAResumeWithoutSessionStartRetells(t *testing.T) {
	goalEnv(t)
	const sid = "sess-resume-silent"
	root := goalRepo(t, sid)
	runHook(t, "SessionStart", payload("SessionStart", sid, root, map[string]any{"source": "startup"}))
	runHook(t, "SessionEnd", payload("SessionEnd", sid, root, map[string]any{"reason": "other"}))
	before, _ := constraints.Load(museScope(t, sid, root))
	out, _ := runHook(t, "UserPromptSubmit", payload("UserPromptSubmit", sid, root, map[string]any{"prompt": "carry on"}))
	toldTheGoal(t, "UserPromptSubmit", contextOf(t, "UserPromptSubmit", out))
	after, _ := constraints.Load(museScope(t, sid, root))
	if after.PromptRevision != before.PromptRevision+1 {
		t.Fatalf("the prompt was not queued: revision %d -> %d", before.PromptRevision, after.PromptRevision)
	}
	if out, _ := runHook(t, "UserPromptSubmit", payload("UserPromptSubmit", sid, root, map[string]any{"prompt": "and more"})); strings.Contains(out, "rework the login page") {
		t.Fatalf("the next prompt re-told again: %q", out)
	}
}

// Compaction re-tells on the next prompt: Muse's PostCompact is not known to
// take context.
func TestMuseCompactionRetellsOnTheNextPrompt(t *testing.T) {
	goalEnv(t)
	const sid = "sess-compact"
	root := goalRepo(t, sid)
	runHook(t, "SessionStart", payload("SessionStart", sid, root, map[string]any{"source": "startup"}))
	if out, _ := runHook(t, "PostCompact", payload("PostCompact", sid, root, map[string]any{"trigger": "soft"})); out != "" {
		t.Fatalf("PostCompact wrote %q", out)
	}
	out, _ := runHook(t, "UserPromptSubmit", payload("UserPromptSubmit", sid, root, map[string]any{"prompt": "go on"}))
	toldTheGoal(t, "UserPromptSubmit", contextOf(t, "UserPromptSubmit", out))
}

// A drifting edit is held once with the reminder as its reason (Muse is not
// known to take context on PreToolUse); the identical retry runs; a second
// drifting edit asks the developer, whose `ack drift` reply the prompt hook
// consumes; the run's Stop reviews the flagged change once.
func TestMuseDriftIsHeldOnceThenAskedThenReviewed(t *testing.T) {
	f := goalEnv(t)
	const sid = "sess-drift"
	root := goalRepo(t, sid)
	runHook(t, "SessionStart", payload("SessionStart", sid, root, map[string]any{"source": "startup"}))

	seedModelGoalBreak(t, museScope(t, sid, root), "src/api/auth.ts")
	held := hookflowtest.PreviousPreTool(t, museScope(t, sid, root), outputContract{}, editAuth(sid, root, "call_0001", "fetch('/v2/login')"), sid, "")
	reason := denyReasonOf(t, held)
	for _, want := range []string{"rework the login page", modeledGoalReason, "make the same call again"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("held reason lacks %q:\n%s", want, reason)
		}
	}
	hookflowtest.PreviousPreTool(t, museScope(t, sid, root), outputContract{}, editAuth(sid, root, "old-pass", "fetch('/v2/login')"), sid, "")
	gates := gateRowCount(f)
	if out, _ := runHook(t, "PreToolUse", editAuth(sid, root, "call_0002", "fetch('/v2/login')")); out != "" {
		t.Fatalf("the identical retry wrote %q", out)
	}
	if gateRowCount(f) == gates {
		t.Fatal("the retry did not reach core")
	}
	seedModelGoalBreak(t, museScope(t, sid, root), "src/api/auth.ts")
	asked := hookflowtest.PreviousPreTool(t, museScope(t, sid, root), outputContract{}, editAuth(sid, root, "call_0003", "fetch('/v3/login')"), sid, "")
	if r := denyReasonOf(t, asked); !strings.Contains(r, "Original goal (recorded):") || !strings.Contains(r, "Allow once") {
		t.Fatalf("the repeat did not ask: %s", r)
	}
	ack, _ := runHook(t, "UserPromptSubmit", payload("UserPromptSubmit", sid, root, map[string]any{"prompt": "ack drift once the v3 route is part of this task"}))
	if strings.Contains(ack, `"decision":"block"`) || !strings.Contains(ack, "no extra developer message") {
		t.Fatalf("the ack did not continue: %q", ack)
	}
	if out, _ := runHook(t, "PreToolUse", editAuth(sid, root, "call_0004", "fetch('/v3/login')")); out != "" {
		t.Fatalf("the acknowledged retry wrote %q", out)
	}

	stop, _ := runHook(t, "Stop", payload("Stop", sid, root, map[string]any{"stop_hook_active": false, "last_assistant_message": "done"}))
	var line struct{ Decision, Reason string }
	if len(stop) >= maxStdoutBytes || json.Unmarshal([]byte(stop), &line) != nil || line.Decision != "block" ||
		!strings.Contains(line.Reason, "src/api/auth.ts") || !strings.HasSuffix(line.Reason, hookflow.ReviewInstruction) {
		t.Fatalf("Stop = %q, want the review", stop)
	}
	if out, _ := runHook(t, "Stop", payload("Stop", sid, root, map[string]any{"stop_hook_active": true, "last_assistant_message": "kept it"})); out != "" {
		t.Fatalf("the Stop after the review wrote %q", out)
	}
}

func gateRowCount(f *fakecore.Server) int {
	n := 0
	for _, r := range f.Inbox() {
		if r.EventType() != "" {
			n++
		}
	}
	return n
}

// A subagent the model starts is told the goal in its own context; Muse's
// own observers are not.
func TestMuseSubagentStartRetellsExceptToObservers(t *testing.T) {
	logRoot := pointSessionLogs(t)
	goalEnv(t)
	const sid = "sess-0001"
	root := goalRepo(t, sid)
	writeParentJournal(t, logRoot, sid,
		linkRecord(sid, "sess-0002", "worker"),
		linkRecord(sid, "sess-0003", "skill-reminder"))
	runHook(t, "SessionStart", payload("SessionStart", sid, root, map[string]any{"source": "startup"}))

	sub := func(child, agent string) string {
		return payload("SubagentStart", child, root, map[string]any{"subagent_id": agent, "child_session_id": child, "turn_id": child})
	}
	out, _ := runHook(t, "SubagentStart", sub("sess-0002", "worker"))
	toldTheGoal(t, "SubagentStart", contextOf(t, "SubagentStart", out))
	if out, _ := runHook(t, "SubagentStart", sub("sess-0003", "skill-reminder")); out != "" {
		t.Fatalf("an observer was told the goal: %q", out)
	}
}

// Every context line stays under Muse's 16 KiB output cap, however long the
// goal and however much escaping it needs.
func TestMuseContextLineFitsTheOutputCap(t *testing.T) {
	goalEnv(t)
	const sid = "sess-big"
	root := goalRepo(t, sid)
	if _, err := constraints.Update(museScope(t, sid, root), func(s *constraints.State) error {
		s.Extracted.Goal.Text = strings.Repeat("\"quoted\" <goal> & ", 900)
		for i := range 40 {
			constraints.AddConstraint(s, strings.Repeat("\"rule\" ", 30)+string(rune('a'+i%26)), constraints.SourceCLI)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out, _ := runHook(t, "SessionStart", payload("SessionStart", sid, root, map[string]any{"source": "startup"}))
	if ctx := contextOf(t, "SessionStart", out); !strings.Contains(ctx, "quoted") {
		t.Fatalf("context lost the goal: %q", ctx[:min(len(ctx), 200)])
	}
}

// Every hook the goal memory answers on is one the installer registers.
func TestInstallerRegistersEveryGoalMemoryHook(t *testing.T) {
	installed := map[HookName]bool{}
	for _, h := range installedEvents() {
		installed[h] = true
	}
	for _, h := range []HookName{HookSessionStart, HookSessionEnd, HookUserPromptSubmit, HookPreToolUse, HookPostToolUse,
		HookSubagentStart, HookStop, HookPostCompact} {
		if !installed[h] {
			t.Errorf("%s is not installed", h)
		}
	}
}

// The context lines, byte for byte: the same block Claude Code and Codex
// are re-told, in Muse's hookSpecificOutput shape.
func TestMuseGoalContextGolden(t *testing.T) {
	logRoot := pointSessionLogs(t)
	goalEnv(t)
	storageCleanupOff(t)
	// This golden describes an available provider, independent of host tools.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "muse"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	const sid = "sess-0001"
	root := goalRepo(t, sid)
	writeParentJournal(t, logRoot, sid, linkRecord(sid, "sess-0002", "worker"))
	st, _ := constraints.Load(museScope(t, sid, root))
	block := constraints.Render(st)
	want := func(hook string) string {
		b, _ := marshal(map[string]any{"hookSpecificOutput": map[string]any{"additionalContext": block, "hookEventName": hook}})
		return string(b) + "\n"
	}
	if out, _ := runHook(t, "SessionStart", payload("SessionStart", sid, root, map[string]any{"source": "startup"})); out != want("SessionStart") {
		t.Fatalf("SessionStart:\n%s\nwant:\n%s", out, want("SessionStart"))
	}
	sub := payload("SubagentStart", "sess-0002", root, map[string]any{"subagent_id": "worker", "child_session_id": "sess-0002", "turn_id": "sess-0002"})
	if out, _ := runHook(t, "SubagentStart", sub); out != want("SubagentStart") {
		t.Fatalf("SubagentStart:\n%s\nwant:\n%s", out, want("SubagentStart"))
	}
}

// A subagent's prompt or Stop is not the developer's: it neither feeds the
// parent's goal nor ends the parent's run.
func TestMuseFoldedSubagentPromptAndStopLeaveTheParentAlone(t *testing.T) {
	logRoot := pointSessionLogs(t)
	goalEnv(t)
	const sid = "sess-0001"
	root := goalRepo(t, sid)
	writeParentJournal(t, logRoot, sid, linkRecord(sid, "sess-0002", "worker"))
	runHook(t, "SessionStart", payload("SessionStart", sid, root, map[string]any{"source": "startup"}))
	scope := museScope(t, sid, root)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.FlagChange(s, constraints.FlaggedChange{Path: "src/api/auth.ts", Kind: constraints.SignalOutsideArea, Reason: "x"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := constraints.Load(scope)
	runHook(t, "UserPromptSubmit", payload("UserPromptSubmit", "sess-0002", root, map[string]any{"prompt": "subagent task"}))
	if out, _ := runHook(t, "Stop", payload("Stop", "sess-0002", root, map[string]any{"stop_hook_active": false})); out != "" {
		t.Fatalf("a subagent's Stop wrote %q", out)
	}
	after, _ := constraints.Load(scope)
	if after.PromptRevision != before.PromptRevision || len(after.Run.Flagged) != 1 || after.Run.ReviewSent {
		t.Fatalf("the parent changed: revision %d -> %d, run %+v", before.PromptRevision, after.PromptRevision, after.Run)
	}
}

// A hold can deliver a modeled finding about an earlier action. If Core
// denies the retry, Review still has only the earlier action.
func TestMuseHeldRetryCoreDeniesIsNotFlagged(t *testing.T) {
	goalEnv(t)
	const sid = "sess-held-core-deny"
	root := goalRepo(t, sid)
	serveCore(t, fakecore.Script{Default: allowJSON, Verdicts: map[string]string{"call_0102": verdictJSON("block", "not now")}})
	runHook(t, "SessionStart", payload("SessionStart", sid, root, map[string]any{"source": "startup"}))
	seedModelGoalBreak(t, museScope(t, sid, root), "src/api/auth.ts")
	held := hookflowtest.PreviousPreTool(t, museScope(t, sid, root), outputContract{}, editAuth(sid, root, "call_0101", "fetch('/v2/login')"), sid, "")
	if !strings.Contains(denyReasonOf(t, held), "make the same call again") {
		t.Fatalf("not held: %q", held)
	}
	before, err := constraints.Load(museScope(t, sid, root))
	if err != nil || len(before.Run.Flagged) != 1 || before.Run.Flagged[0].Path != "src/api/auth.ts" {
		t.Fatalf("the hold did not record the already judged action: %+v, %v", before.Run.Flagged, err)
	}
	denied, _ := runHook(t, "PreToolUse", editAuth(sid, root, "call_0102", "fetch('/v2/login')"))
	if !strings.Contains(denyReasonOf(t, denied), "not now") {
		t.Fatalf("core's deny = %q", denied)
	}
	if s, err := constraints.Load(museScope(t, sid, root)); err != nil || len(s.Run.Flagged) != 1 || !reflect.DeepEqual(s.Run.Flagged[0], before.Run.Flagged[0]) {
		t.Fatalf("Core denial altered review evidence: %+v, %v", s.Run.Flagged, err)
	}
}

func TestClearOnlyContinuesOnRequest(t *testing.T) {
	for _, prompt := range []string{"continue", "OpenBox continue after clear"} {
		t.Run(prompt, func(t *testing.T) {
			goalEnv(t)
			root := goalRepo(t, "old")
			runHook(t, "UserPromptSubmit", payload("UserPromptSubmit", "old", root, map[string]any{"prompt": prompt}))
			runHook(t, "SessionEnd", payload("SessionEnd", "old", root, map[string]any{"reason": "other"}))
			out, _ := runHook(t, "SessionStart", payload("SessionStart", "new", root, map[string]any{"source": "clear"}))
			if strings.Contains(out, "do not change the API client") != (prompt != "continue") {
				t.Fatalf("unexpected continuation: %q", out)
			}
		})
	}
}
