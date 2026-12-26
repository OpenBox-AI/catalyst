package codex

import (
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestRecordingBoundaryGatesFinopsCapture(t *testing.T) {
	for _, tc := range []struct {
		name, source, prompt string
		inHome, wantCapture  bool
	}{
		{"project", "startup", "Summarize README", false, true},
		{"tool-home", "startup", "Summarize README", true, false},
		{"suggestion", "fork", nextMessagePrompt, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := standaloneHookEnv(t)
			armEgressTripwire(t)
			t.Setenv(devconfig.EnvFinops, "1")
			ledger, err := finops.Open(home)
			if err != nil {
				t.Fatal(err)
			}
			status, err := ledger.Status()
			if err != nil {
				t.Fatal(err)
			}
			on := true
			if status, err = ledger.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &on}); err != nil {
				t.Fatal(err)
			}
			cwd := t.TempDir()
			toolHome := t.TempDir()
			t.Setenv("CODEX_HOME", toolHome)
			if tc.inHome {
				cwd = toolHome
			}
			for _, hook := range []HookName{HookSessionStart, HookUserPromptSubmit, HookStop} {
				event := HookEvent{HookEventName: string(hook), SessionID: "recording-finops", Cwd: cwd, TurnID: "turn"}
				if hook == HookSessionStart {
					event.Source = tc.source
				}
				if hook == HookUserPromptSubmit {
					event.Prompt = tc.prompt
				}
				raw, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				runHook(t, string(hook), string(raw))
			}
			requests, err := ledger.PendingCollections(status.Epoch, 128)
			if err != nil {
				t.Fatal(err)
			}
			if (len(requests) > 0) != tc.wantCapture {
				t.Fatalf("captured %d requests, want capture=%v", len(requests), tc.wantCapture)
			}
		})
	}
}

func TestRecordingBoundary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", "")
	root := filepath.Join(home, ".codex")
	sub := filepath.Join(root, "worktrees", "project")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir      string
		excluded bool
	}{
		{root, true}, {sub, true}, {root + "-backup", false},
		{filepath.Join(home, "repo", ".codex"), false}, {"", false}, {".codex", false},
	} {
		if got := startsInCodexHome(tc.dir); got != tc.excluded {
			t.Errorf("startsInCodexHome(%q) = %t, want %t", tc.dir, got, tc.excluded)
		}
	}
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(root, alias); err == nil {
		t.Setenv("CODEX_HOME", alias)
		if !startsInCodexHome(sub) || !startsInCodexHome(filepath.Join(alias, "worktrees")) {
			t.Error("symlinked Codex home and its real path must match")
		}
	}
	t.Setenv("CODEX_HOME", filepath.Join(home, "custom"))
	if startsInCodexHome(root) || !startsInCodexHome(filepath.Join(home, "custom", "anywhere")) {
		t.Error("the recording boundary must follow the active Codex home")
	}
}

func TestRecordingDecisionSurvivesActiveSession(t *testing.T) {
	st := sessionstate.Store{Dir: t.TempDir()}
	for _, want := range []sessionstate.RecordingPin{sessionstate.ExcludeSession, sessionstate.RecordSession} {
		if got, err := st.PinRecording("active", want); err != nil || got != sessionstate.ExcludeSession {
			t.Fatalf("the first decision must win, got %v, %v", got, err)
		}
	}
	files, err := filepath.Glob(filepath.Join(st.Dir, "*.recording"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one routing decision: %v, %v", files, err)
	}
	old := time.Now().Add(-2 * sessionstate.GCMaxAge)
	if err := os.Chtimes(files[0], old, old); err != nil {
		t.Fatal(err)
	}
	if got, err := st.RecordingExcluded("active"); !got || err != nil {
		t.Fatalf("active session lost its routing decision: %v, %v", got, err)
	}
	now := time.Now()
	if err := st.GC(now, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(files[0]); err != nil {
		t.Fatalf("an active decision was collected: %v", err)
	}
	if err := st.GC(now.Add(2*sessionstate.GCMaxAge), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(files[0]); !os.IsNotExist(err) {
		t.Fatalf("an abandoned decision was retained, stat returned %v", err)
	}
}

func TestConcurrentForkHooksReleaseOneStart(t *testing.T) {
	st := sessionstate.Store{Dir: t.TempDir()}
	pending := sessionstate.ForkRecording(json.RawMessage(`{"Cwd":"/project"}`))
	if _, err := st.PinRecording("fork", pending); err != nil {
		t.Fatal(err)
	}
	const hooks = 10
	starts := make(chan sessionstate.RecordingPin, hooks)
	for range hooks {
		go func() {
			current, previous, err := st.ResolveForkRecording("fork", sessionstate.RecordSession)
			if err != nil || current != sessionstate.RecordSession {
				t.Errorf("could not record fork: %q, %v", current, err)
			}
			starts <- previous
		}()
	}
	count := 0
	for range hooks {
		if <-starts == pending {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("released %d original starts", count)
	}
	current, previous, err := st.ResolveForkRecording("fork", sessionstate.SuggestionSession)
	if current != sessionstate.RecordSession || previous != "" || err != nil {
		t.Fatalf("late duplicate reclassified ordinary fork: %q, %q, %v", current, previous, err)
	}
}

func TestCodexHomeSessionRecording(t *testing.T) {
	home := standaloneHookEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	armEgressTripwire(t)
	t.Setenv("OPENBOX_SAFETY_PRESET", "lockdown")
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	inside := filepath.Join(dir, "any-subdirectory")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	const hidden = "0195c7e4-fafa-7000-8000-000000000001"
	const child = "0195c7e4-fafa-7000-8000-000000000002"
	const visible = "0195c7e4-fafa-7000-8000-000000000003"
	traceDir := t.TempDir()
	defer trace.SetDefault(&trace.Writer{Dir: traceDir})()
	send := func(event, id, cwd string, fields map[string]string) string {
		t.Helper()
		p := map[string]string{"hook_event_name": event, "session_id": id, "cwd": cwd,
			"turn_id": "turn-1", "transcript_path": filepath.Join(dir, "sessions", "rollout.jsonl")}
		for key, value := range fields {
			p[key] = value
		}
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := runHook(t, event, string(b))
		return out
	}
	send("SessionStart", hidden, inside, map[string]string{"source": "startup"})
	send("SubagentStart", hidden, inside, map[string]string{"agent_id": child, "agent_type": "worker"})
	send("UserPromptSubmit", hidden, project, map[string]string{"prompt": "Organize the next build."})
	runHook(t, "PreToolUse", safetyBash(hidden, project, "pwd", "read"))
	send("PostToolUse", hidden, project, map[string]string{"tool_name": "Bash", "tool_response": "ok"})
	out, _ := runHook(t, "PreToolUse", safetyBash(hidden, project, "echo "+atrFixtureCredential(), "blocked"))
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "ATR-") {
		t.Fatalf("excluded session lost its ATR block: %q", out)
	}
	if out := send("UserPromptSubmit", hidden, project, map[string]string{"prompt": "allow S-1 once"}); strings.Contains(out, "allowed for this exact call") {
		t.Fatalf("excluded session treated a legacy reply as approval: %q", out)
	}
	send("Stop", hidden, project, nil)
	send("SessionEnd", hidden, project, nil)

	send("SessionStart", visible, project, map[string]string{"source": "startup"})
	send("UserPromptSubmit", visible, project, map[string]string{"prompt": "Improve the build documentation."})
	runHook(t, "PreToolUse", codexPreTool(visible, project, "Write", "write", map[string]string{"file_path": filepath.Join(inside, "notes.md"), "content": "notes"}))
	runHook(t, "PreToolUse", safetyBash(visible, inside, "pwd", "moved"))

	states, err := constraints.List(provider)
	if err != nil || len(states) != 1 || states[0].SessionID != visible || states[0].PendingExtraction == nil {
		t.Fatalf("want only the project session and its pending goal, got %d state(s), %v", len(states), err)
	}
	st, err := sessionstate.StoreFor(provider)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{hidden, child} {
		if excluded, err := st.RecordingExcluded(id); err != nil || !excluded {
			t.Errorf("late model captures for %s: excluded=%v, err=%v", id, excluded, err)
		}
	}
	rows, _, err := trace.Read(traceDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	seenWrite, seenMoved := false, false
	for _, r := range rows {
		if r.SessionID == hidden {
			t.Fatalf("excluded session wrote a routine trace: %s", r.Stage)
		}
		if r.SessionID == visible && r.Correlation != nil {
			switch r.Correlation.ToolCallID {
			case "write":
				seenWrite = true
			case "moved":
				seenMoved = true
			}
		}
	}
	if !seenWrite || !seenMoved {
		t.Fatalf("project activity missing: write=%v moved=%v", seenWrite, seenMoved)
	}
	findings, err := store.ReadAll(store.Dir(home), time.Time{})
	if err != nil || len(findings) == 0 {
		t.Fatalf("safety findings missing: %v", err)
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}

func TestNextMessageForkRecording(t *testing.T) {
	standaloneHookEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	armEgressTripwire(t)
	t.Setenv("OPENBOX_SAFETY_PRESET", "lockdown")
	dir := t.TempDir()
	traceDir := t.TempDir()
	defer trace.SetDefault(&trace.Writer{Dir: traceDir})()
	st, err := sessionstate.StoreFor(provider)
	if err != nil {
		t.Fatal(err)
	}
	send := func(hook HookName, sid, source, transcript, prompt string) {
		t.Helper()
		raw, err := json.Marshal(HookEvent{HookEventName: string(hook), SessionID: sid, Cwd: dir,
			TurnID: "turn", Source: source, TranscriptPath: transcript, Prompt: prompt})
		if err != nil {
			t.Fatal(err)
		}
		runHook(t, string(hook), string(raw))
	}
	const hidden = "suggestion-fork"
	send(HookSessionStart, hidden, "fork", "", "")
	send(HookUserPromptSubmit, hidden, "", "", nextMessagePrompt)
	send(HookUserPromptSubmit, hidden, "", "", nextMessagePrompt)
	send(HookStop, hidden, "", "", "")
	send(HookSessionEnd, hidden, "", "", "")
	if pin, err := st.Recording(hidden); pin != sessionstate.SuggestionSession || err != nil {
		t.Fatalf("late model recording: pin %q, error %v", pin, err)
	}
	// A missing rollout or a copy of the prompt alone must not hide a chat.
	for _, tc := range []struct{ id, source, rollout, prompt string }{
		{"ordinary-fork", "fork", "", "Help with login"},
		{"pasted-prompt", "startup", "", nextMessagePrompt},
		{"saved-fork", "fork", "/project/rollout.jsonl", nextMessagePrompt},
		{"edited-prompt", "fork", "", nextMessagePrompt + " My question follows."},
	} {
		send(HookSessionStart, tc.id, tc.source, tc.rollout, "")
		send(HookUserPromptSubmit, tc.id, "", tc.rollout, tc.prompt)
		if pin, err := st.Recording(tc.id); err != nil || pin != sessionstate.RecordSession {
			t.Errorf("%s: pin %q, error %v", tc.id, pin, err)
		}
	}
	rows, _, err := trace.Read(traceDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	for _, r := range rows {
		if r.SessionID == hidden {
			t.Fatalf("suggestion wrote routine history at %s", r.Stage)
		}
		if r.SessionID == "ordinary-fork" && r.Stage == "activity.local" && r.EventType == "SessionStarted" {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("ordinary fork recorded %d starts", starts)
	}
	states, err := constraints.List(provider)
	if err != nil || len(states) != 4 {
		t.Fatalf("recorded sessions: %d, error %v", len(states), err)
	}
	for _, state := range states {
		if state.SessionID == hidden || state.PromptRevision != 1 {
			t.Fatalf("unexpected goal state for %s, revision %d", state.SessionID, state.PromptRevision)
		}
	}
	out, _ := runHook(t, "PreToolUse", safetyBash(hidden, dir, "echo "+atrFixtureCredential(), "blocked"))
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "ATR-") {
		t.Fatalf("suggestion bypassed safety: %q", out)
	}
	send(HookUserPromptSubmit, hidden, "", "", "Now review the login flow.")
	states, err = constraints.List(provider)
	if err != nil || len(states) != 5 {
		t.Fatalf("new human turn missing: %d sessions, error %v", len(states), err)
	}
}

func TestCodexHomePermissionRequest(t *testing.T) {
	gateEnv(t)
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	serveVerdictServer(t, `{"verdict":"block","reason":"writes outside the workspace","policy_id":"p9"}`)
	cwd, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	event := strings.Replace(permissionEvent("excluded-permission"), `"cwd":"/r"`, `"cwd":`+string(cwd), 1)
	out, _ := runHook(t, "PermissionRequest", event)
	var answer permissionRequestOutput
	if err := json.Unmarshal([]byte(out), &answer); err != nil || answer.HookSpecificOutput.Decision.Behavior != codexDecisionDeny {
		t.Fatalf("expected the Core policy denial, got %q (%v)", out, err)
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}

func TestCodexHomeHaltReplay(t *testing.T) {
	gateEnv(t)
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	cwd, _ := json.Marshal(dir)
	const id = "excluded-halt"
	srv := serveVerdictServer(t, `{"verdict":"halt","reason":"policy violation","policy_id":"p2"}`)
	runHook(t, "UserPromptSubmit", strings.Replace(promptEvent(id), `"cwd":"/r"`, `"cwd":`+string(cwd), 1))
	before := srv.Hits()
	out, _ := runHook(t, "PreToolUse", toolEvent(id))
	if before == 0 || srv.Hits() != before || !strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("the halted session must deny locally, got %q", out)
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}

func TestCodexHomeRepositoryRule(t *testing.T) {
	standaloneHookEnv(t)
	armEgressTripwire(t)
	project := standaloneRuleCheckout(t)
	t.Setenv("CODEX_HOME", filepath.Dir(project))
	out, _ := runHook(t, "PreToolUse", codexPreTool("excluded-rule", project, "apply_patch", "edit", map[string]string{
		"command": "*** Begin Patch\n*** Add File: forbidden/x.txt\n+hello\n*** End Patch",
	}))
	assertForbiddenRuleDenial(t, out)
	if states, err := constraints.List(provider); err != nil || len(states) != 0 {
		t.Fatalf("repository rule left %d recorded sessions, err=%v", len(states), err)
	}
}

func TestCodexHomeAuthoredRuleKeepsExcludedSessionPrivate(t *testing.T) {
	standaloneHookEnv(t)
	armEgressTripwire(t)
	project := standaloneRuleCheckout(t)
	t.Setenv("CODEX_HOME", filepath.Dir(project))
	rule := `version: 1
rules:
  - label: explain-changes
    instruction: Explain user-facing changes
    check:
      kind: judged
      family: text-criterion
      criterion: Explain user-facing changes
    on_violation: acknowledge
    on_timeout: allow
    owner: me
`
	// Configure a reachable score endpoint. Neither the rule nor the security
	// pass may submit the input from an excluded session.
	t.Setenv(devconfig.EnvContentCapture, "1")
	const content = "excluded-session-content-canary"
	var scores atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scores.Add(1)
		var request struct{ State string }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if strings.Contains(request.State, content) {
			t.Error("excluded patch content reached the scorer")
		}
		http.Error(w, "unexpected score request", http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	cfg, err := json.Marshal(map[string]string{"adapter": "jev-style", "endpoint": server.URL + "/v1/score"})
	if err != nil {
		t.Fatal(err)
	}
	if err := lms.SaveInference(lms.InferenceConfig{ActionJudge: cfg}); err != nil {
		t.Fatal(err)
	}
	const id = "excluded-judged"
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	edits := func(file string) map[string]string {
		return map[string]string{"command": "*** Begin Patch\n*** Add File: " + file + "\n+" + content + "\n*** End Patch"}
	}
	clean, _ := runHook(t, "PreToolUse", codexPreTool(id, project, "apply_patch", "clean", edits("first.txt")))
	path := filepath.Join(project, ".openbox", "constraints.yaml")
	if err := os.WriteFile(path, []byte(rule), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"first.txt", "second.txt"} {
		patch := edits(file)
		out, _ := runHook(t, "PreToolUse", codexPreTool(id, project, "apply_patch", "edit-"+file, patch))
		if !conformance.ContextOnlyToolAllow(out) || out != clean ||
			strings.Contains(out, content) || strings.Contains(out, file) || strings.Contains(out, "Explain user-facing changes") {
			t.Fatalf("excluded unchecked edit %q differs from clean allow %q", out, clean)
		}
		// A late provider result must also respect the recording boundary.
		runHook(t, "PostToolUse", codexPostTool(id, project, "apply_patch", "edit-"+file, patch))
	}
	if err := os.WriteFile(path, []byte(strings.Replace(rule, "on_timeout: allow", "on_timeout: block", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	denied, _ := runHook(t, "PreToolUse", codexPreTool(id, project, "apply_patch", "blocked", edits("blocked.txt")))
	if !strings.Contains(denied, `"permissionDecision":"deny"`) || !strings.Contains(denied, "evidence was withheld") || !strings.Contains(denied, "Review is required") || strings.Contains(denied, content) {
		t.Fatalf("blocked timeout: %q", denied)
	}
	if rows, _, err := trace.Read(dir, nil); err != nil || len(rows) != 0 {
		t.Fatalf("excluded input produced durable trace records: %+v, %v", rows, err)
	}
	if n := scores.Load(); n != 0 {
		t.Errorf("excluded session made %d scorer requests", n)
	}

	st, err := sessionstate.StoreFor(provider)
	if err != nil {
		t.Fatal(err)
	}
	qscope, err := hookflow.GoalScopeFor(provider, id, project)
	if err != nil {
		t.Fatal(err)
	}
	qscope.RuleDecisionsOnly = true
	raw, err := st.Load(qscope)
	var persisted map[string]json.RawMessage
	if err != nil && !os.IsNotExist(err) || len(raw) > 0 && (json.Unmarshal(raw, &persisted) != nil || persisted["asks"] != nil || persisted["interruptions"] != nil) {
		t.Fatalf("found active approval state, err=%v", err)
	}
	if strings.Contains(string(raw), content) || strings.Contains(string(raw), "first.txt") || strings.Contains(string(raw), "second.txt") {
		t.Fatal("excluded action content persisted in session state")
	}
	for k := range persisted {
		if k != "post_judgements" && k != "post_judge_runner" {
			t.Fatalf("an unrecorded session persisted %q", k)
		}
	}
	if states, err := constraints.List(provider); err != nil || len(states) != 0 {
		t.Fatalf("an excluded edit left %d recorded sessions, err=%v", len(states), err)
	}
}

func TestWorktreeSuggestionRecordingLifecycle(t *testing.T) {
	standaloneHookEnv(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	root := codexWorktree(t, home)
	st, err := sessionstate.StoreFor(provider)
	if err != nil {
		t.Fatal(err)
	}
	var task string
	if err := json.Unmarshal([]byte(suggestionRequestJSON), &task); err != nil {
		t.Fatal(err)
	}
	ev := HookEvent{SessionID: "background", Source: "startup", Cwd: root}
	check := func(h HookName, want bool) {
		t.Helper()
		record, _ := hookRecording(h, &ev, true, log.Default())
		excluded, err := st.RecordingExcluded(ev.SessionID)
		if err != nil || record != want || excluded == want {
			t.Fatalf("%s: record=%v model exclusion=%v err=%v", h, record, excluded, err)
		}
	}
	check(HookSessionStart, false)
	ev.Source = ""
	ev.Prompt = task
	check(HookUserPromptSubmit, false)
	ev.Prompt = ""
	ev.AgentID = "child"
	check(HookSubagentStart, false)
	if excluded, err := st.RecordingExcluded("child"); err != nil || !excluded {
		t.Fatalf("child exclusion=%v err=%v", excluded, err)
	}
	ev.AgentID = ""
	ev.TranscriptPath = filepath.Join(home, "rollout.jsonl")
	check(HookStop, false)
	check(HookSessionEnd, false)
	ev.Prompt = "Review my changes"
	check(HookUserPromptSubmit, true)
	ev.Cwd = home
	check(HookPreToolUse, true)
	ev.SessionID = "originally-private"
	check(HookSessionStart, false)
	ev.Cwd = root
	check(HookUserPromptSubmit, false)
}

func TestRecordingForkTemplateChangeDoesNotEstablishOrigin(t *testing.T) {
	start := HookEvent{HookEventName: "SessionStart", Source: "fork", SessionID: "example"}
	pin := initialRecording(HookSessionStart, &start, false)
	if pin.ForkStart() == "" {
		t.Fatal("fork was not deferred")
	}
	for _, tc := range []struct {
		prompt string
		want   sessionstate.RecordingPin
	}{
		{nextMessagePrompt, sessionstate.SuggestionSession},
		{strings.Replace(nextMessagePrompt, "Use null only when", "Return null if", 1), sessionstate.RecordSession},
		{"Predict a likely reply for this conversation.", sessionstate.RecordSession},
	} {
		ev := HookEvent{SessionID: start.SessionID, HookEventName: "UserPromptSubmit", Prompt: tc.prompt}
		if got := pendingDecision(pin, HookUserPromptSubmit, &ev); got != tc.want {
			t.Errorf("recording pin %q, want %q", got, tc.want)
		}
		ev.TranscriptPath = "rollout.jsonl"
		if got := pendingDecision(pin, HookUserPromptSubmit, &ev); got != sessionstate.RecordSession {
			t.Fatal("ordinary pasted request excluded")
		}
	}
}
