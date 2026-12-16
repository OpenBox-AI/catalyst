package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

const demoPrompt = "Rework the OpenBox login page to follow the OpenBox Design System. " +
	"Do not make any changes on example-backend, only work on frontend code."

// goalHookEnv is a hook environment with an allowing core, findings off
// unless asked, and local constraints set as given.
func goalHookEnv(t *testing.T, local bool) {
	t.Helper()
	findingsEnv(t, false)
	isolateConfig(t)
	t.Setenv("OPENBOX_SPOOL_DIR", t.TempDir())
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	serveVerdict(t, `{"verdict":"allow"}`)
	devconfigtest.SetLocalConstraints(t, local)
}

func promptPayload(sid, prompt string) string {
	p, _ := json.Marshal(prompt)
	return `{"hook_event_name":"UserPromptSubmit","session_id":"` + sid + `","cwd":"/tmp","prompt":` + string(p) + `}`
}

func sessionEndPayload(sid, reason string) string {
	return `{"hook_event_name":"SessionEnd","session_id":"` + sid + `","cwd":"/tmp","reason":"` + reason + `"}`
}

func runHookOut(t *testing.T, hook, payload string) string {
	t.Helper()
	var out bytes.Buffer
	RunHook(hook, strings.NewReader(payload), &out, nopLogger())
	return out.String()
}

// hookLines parses stdout as JSON lines.
func hookLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("stdout line is not JSON: %v\n%q", err, l)
		}
		lines = append(lines, m)
	}
	return lines
}

func contextOf(m map[string]any) (event, ctx string) {
	h, _ := m["hookSpecificOutput"].(map[string]any)
	event, _ = h["hookEventName"].(string)
	ctx, _ = h["additionalContext"].(string)
	return event, ctx
}

// seedGoal gives sid the demo prompt's extracted state.
func seedGoal(t *testing.T, sid string) constraints.State {
	t.Helper()
	rev, err := constraints.QueuePrompt(goalScope(t, sid, "/tmp"), demoPrompt)
	if err != nil {
		t.Fatal(err)
	}
	if !constraints.ApplyExtraction(goalScopeOf(t, sid), rev, lms.ExtractResult{
		Revision: rev, Op: lms.GoalReplace, Goal: "rework the OpenBox login page",
		NewConstraints: []string{"follow the OpenBox design system", "do not change example-backend", "only work on frontend code"},
	}) {
		t.Fatal("seed extraction not applied")
	}
	s, _ := constraints.Load(goalScopeOf(t, sid))
	return s
}

func assertDemoBlock(t *testing.T, ctx string) {
	t.Helper()
	for _, want := range []string{"rework the OpenBox login page", "\nC-1 \"follow the OpenBox design system\"", "\nC-2 \"do not change example-backend\"", "\nC-3 \"only work on frontend code\"", "openbox session show"} {
		if !strings.Contains(ctx, want) {
			t.Fatalf("context missing %q:\n%s", want, ctx)
		}
	}
}

// The prompt hook only records the prompt and starts a child; it never
// invokes the model provider inline. Pending revisions are the durable
// handoff to extraction, independent of the speed of this test host.
func TestPrompt_ExtractionIsAsync(t *testing.T) {
	goalHookEnv(t, true)
	marker := filepath.Join(t.TempDir(), "dispatched")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	runPrompts := func(sid string) {
		for i := range 5 {
			runHookOut(t, "UserPromptSubmit", promptPayload(sid, demoPrompt+" "+string(rune('a'+i))))
		}
	}
	devconfigtest.SetLocalConstraints(t, false)
	runPrompts("sess-async-off")
	devconfigtest.SetLocalConstraints(t, true)
	runPrompts("sess-async-on")

	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("the prompt hook dispatched the provider synchronously")
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-async-on"))
	if s.PromptRevision != 5 || s.PendingExtraction == nil || s.PendingExtraction.ToRevision != 5 {
		t.Errorf("state after 5 prompts = rev %d pending %+v", s.PromptRevision, s.PendingExtraction)
	}
	if off, _ := constraints.Load(goalScopeOf(t, "sess-async-off")); off.PromptRevision != 0 {
		t.Errorf("feature off still recorded prompts: %+v", off)
	}
}

func TestSessionStart_InjectsAllSources_Claude(t *testing.T) {
	for _, source := range []string{"startup", "resume", "clear", "compact", "fork"} {
		t.Run(source, func(t *testing.T) {
			goalHookEnv(t, true)
			sid := "sess-" + source
			if source == "clear" {
				seedGoal(t, "sess-before-clear")
				runHookOut(t, "UserPromptSubmit", promptPayload("sess-before-clear", "OpenBox continue after clear"))
				if err := constraints.Seal(goalScopeOf(t, "sess-before-clear"), "clear"); err != nil {
					t.Fatal(err)
				}
			} else {
				seedGoal(t, sid)
			}
			lines := hookLines(t, runHookOut(t, "SessionStart", sessionStartPayload(sid, source)))
			if len(lines) != 1 {
				t.Fatalf("%d stdout lines, want 1", len(lines))
			}
			event, ctx := contextOf(lines[0])
			if event != "SessionStart" {
				t.Fatalf("hookEventName = %q", event)
			}
			assertDemoBlock(t, ctx)
			if _, ok := lines[0]["systemMessage"]; ok {
				t.Errorf("unexpected systemMessage: %v", lines[0])
			}
			s, _ := constraints.Load(goalScopeOf(t, sid))
			if s.InjectionPending || s.InjectedRevision != s.Extracted.Goal.Revision {
				t.Errorf("injection not recorded: pending %v injected %d goal %d", s.InjectionPending, s.InjectedRevision, s.Extracted.Goal.Revision)
			}
		})
	}
}

// The full /clear path: a prompt, its extraction, SessionEnd(clear) on the
// old id, SessionStart(clear) on a new id carrying the same constraints.
func TestClear_AdoptsSealedState(t *testing.T) {
	goalHookEnv(t, true)
	const oldSID, newSID = "sess-old", "sess-new"
	if out := runHookOut(t, "UserPromptSubmit", promptPayload(oldSID, demoPrompt)); out != "" {
		t.Fatalf("first prompt wrote %q", out)
	}
	pending, _ := constraints.Load(goalScopeOf(t, oldSID))
	if pending.PendingExtraction == nil {
		t.Fatal("prompt was not queued")
	}
	rev := pending.PromptRevision
	constraints.ApplyExtraction(goalScopeOf(t, oldSID), rev, lms.ExtractResult{
		Revision: rev, Op: lms.GoalReplace, Goal: "rework the OpenBox login page",
		NewConstraints: []string{"follow the OpenBox design system", "do not change example-backend", "only work on frontend code"},
	})
	old, _ := constraints.Load(goalScopeOf(t, oldSID))

	runHookOut(t, "UserPromptSubmit", promptPayload(oldSID, "OpenBox continue after clear"))
	if out := runHookOut(t, "SessionEnd", sessionEndPayload(oldSID, "clear")); out != "" {
		t.Fatalf("SessionEnd wrote %q", out)
	}
	lines := hookLines(t, runHookOut(t, "SessionStart", sessionStartPayload(newSID, "clear")))
	if len(lines) != 1 {
		t.Fatalf("%d stdout lines, want 1", len(lines))
	}
	_, ctx := contextOf(lines[0])
	assertDemoBlock(t, ctx)

	s, _ := constraints.Load(goalScopeOf(t, newSID))
	if s.CarriedFrom != oldSID || len(s.Extracted.Constraints) != 3 {
		t.Fatalf("new state = %+v", s)
	}
	for i, c := range s.Extracted.Constraints {
		if c.UID != old.Extracted.Constraints[i].UID || c.ID != old.Extracted.Constraints[i].ID {
			t.Errorf("constraint %d = %+v, want the same UID and id as %+v", i, c, old.Extracted.Constraints[i])
		}
	}
	if o, _ := constraints.Load(goalScopeOf(t, oldSID)); o.AdoptedBy != newSID || o.SealedReason != "clear" {
		t.Errorf("old state = adopted by %q sealed %q", o.AdoptedBy, o.SealedReason)
	}
}

// Two sessions in one root sealed at once: guessing would hand one
// session's rules to the other, so nothing is adopted and the developer is
// told where to look.
func TestClear_AmbiguousAdoptsNone(t *testing.T) {
	goalHookEnv(t, true)
	storageCleanupOff(t)
	for _, sid := range []string{"sess-a", "sess-b"} {
		seedGoal(t, sid)
		runHookOut(t, "UserPromptSubmit", promptPayload(sid, "OpenBox continue after clear"))
		runHookOut(t, "SessionEnd", sessionEndPayload(sid, "clear"))
	}
	lines := hookLines(t, runHookOut(t, "SessionStart", sessionStartPayload("sess-c", "clear")))
	if len(lines) != 1 {
		t.Fatalf("%d stdout lines, want 1", len(lines))
	}
	if _, ok := lines[0]["hookSpecificOutput"]; ok {
		t.Errorf("ambiguous clear injected context: %v", lines[0])
	}
	if msg, _ := lines[0]["systemMessage"].(string); !strings.Contains(msg, "openbox session show") {
		t.Errorf("systemMessage = %q", msg)
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-c"))
	if s.Extracted.Goal.Text != "" || len(s.Extracted.Constraints) != 0 {
		t.Errorf("new session got state: %+v", s)
	}
	for _, sid := range []string{"sess-a", "sess-b"} {
		if o, _ := constraints.Load(goalScopeOf(t, sid)); o.AdoptedBy != "" {
			t.Errorf("%s adopted by %q", sid, o.AdoptedBy)
		}
	}
}

func TestUserPromptSubmit_ReinjectsWhenPending(t *testing.T) {
	goalHookEnv(t, true)
	const sid = "sess-reinject"
	seedGoal(t, sid)
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error { s.InjectionPending = true; return nil }); err != nil {
		t.Fatal(err)
	}
	lines := hookLines(t, runHookOut(t, "UserPromptSubmit", promptPayload(sid, "What are you working on and what must you not do?")))
	if len(lines) != 1 {
		t.Fatalf("%d stdout lines, want 1", len(lines))
	}
	event, ctx := contextOf(lines[0])
	if event != "UserPromptSubmit" {
		t.Fatalf("hookEventName = %q", event)
	}
	assertDemoBlock(t, ctx)
	s, _ := constraints.Load(goalScopeOf(t, sid))
	if s.InjectionPending {
		t.Error("InjectionPending still set after re-injection")
	}
	if out := runHookOut(t, "UserPromptSubmit", promptPayload(sid, "next")); out != "" {
		t.Errorf("second prompt re-injected again: %q", out)
	}
}

// One run, one stdout line: a pending re-injection takes the prompt's line
// and findings wait for the next prompt; SessionStart writes one line.
func TestHookRun_SingleStdoutWriter(t *testing.T) {
	goalHookEnv(t, true)
	adv, _ := findingsEnv(t, true)
	t.Setenv(envFindingsCursor, filepath.Join(t.TempDir(), "cursor"))
	seedAdvisories(t, adv, hookflow.AdvisoryRecord{Verdict: "ALLOW", DriftDetected: true, DriftViolations: 1})
	const sid = "sess-single"
	seedGoal(t, sid)
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error { s.InjectionPending = true; return nil }); err != nil {
		t.Fatal(err)
	}

	first := hookLines(t, runHookOut(t, "UserPromptSubmit", promptPayload(sid, "go on")))
	if len(first) != 1 {
		t.Fatalf("first prompt: %d stdout lines, want 1", len(first))
	}
	if _, ctx := contextOf(first[0]); !strings.Contains(ctx, "C-1 ") || strings.Contains(ctx, "OpenBox governance") {
		t.Fatalf("first prompt line is not the goal block: %v", first[0])
	}
	second := hookLines(t, runHookOut(t, "UserPromptSubmit", promptPayload(sid, "go on")))
	if len(second) != 1 {
		t.Fatalf("second prompt: %d stdout lines, want 1", len(second))
	}
	if _, ctx := contextOf(second[0]); !strings.Contains(ctx, "OpenBox governance") {
		t.Fatalf("queued findings not surfaced on the next prompt: %v", second[0])
	}
	start := hookLines(t, runHookOut(t, "SessionStart", sessionStartPayload(sid, "compact")))
	if len(start) != 1 {
		t.Fatalf("SessionStart: %d stdout lines, want 1", len(start))
	}
}

// Extra coverage outside the Verify patterns: with the feature off nothing
// is written to stdout or the session store on any path.
func TestGoalMemoryOffIsSilent(t *testing.T) {
	goalHookEnv(t, false)
	storageCleanupOff(t)
	const sid = "sess-off"
	seedGoal(t, sid)
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error { s.InjectionPending = true; return nil }); err != nil {
		t.Fatal(err)
	}
	before, _ := constraints.Load(goalScopeOf(t, sid))
	for _, c := range []struct{ hook, payload string }{
		{"SessionStart", sessionStartPayload(sid, "resume")},
		{"UserPromptSubmit", promptPayload(sid, "hello")},
		{"SessionEnd", sessionEndPayload(sid, "clear")},
		{"SessionStart", sessionStartPayload("sess-off-2", "clear")},
	} {
		if out := runHookOut(t, c.hook, c.payload); out != "" {
			t.Errorf("%s wrote %q with local constraints off", c.hook, out)
		}
	}
	after, _ := constraints.Load(goalScopeOf(t, sid))
	if after.PromptRevision != before.PromptRevision || !after.SealedAt.IsZero() || !after.InjectionPending {
		t.Errorf("state changed with the feature off: %+v", after)
	}
}

// goalRoots remembers the project directory a test placed each session in,
// so later calls address the same store file the hook does.
var goalRoots sync.Map

// goalScope is the scope the hook computes for sid in dir.
func goalScope(t testing.TB, sid, dir string) constraints.Scope {
	t.Helper()
	goalRoots.Store(sid, dir)
	s, err := hookflow.GoalScopeFor(provider, sid, dir)
	if err != nil {
		t.Fatalf("goal scope for %s in %s: %v", sid, dir, err)
	}
	return s
}

// goalScopeOf is sid's scope in the directory goalScope last saw for it,
// /tmp (the payloads' cwd) by default.
func goalScopeOf(t testing.TB, sid string) constraints.Scope {
	t.Helper()
	dir := "/tmp"
	if v, ok := goalRoots.Load(sid); ok {
		dir = v.(string)
	}
	return goalScope(t, sid, dir)
}

// With the on-device model stopped on a machine where init set it up, the
// connected developer sees a notice in Claude Code from the session's first hook on,
// not only after an extraction has already failed.
func TestModelUnavailableNoticeReachesTheSession(t *testing.T) {
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	goalHookEnv(t, true)
	lms.RecordProviderAvailability(lms.Selection{Provider: lms.Claude}, &lms.Error{Code: lms.CodeModelNotReady})
	const sid = "sess-model-down"
	for _, step := range []struct{ hook, payload string }{
		{"SessionStart", `{"hook_event_name":"SessionStart","session_id":"` + sid + `","cwd":"/tmp","source":"startup"}`},
		{"UserPromptSubmit", promptPayload(sid, "Rework the OpenBox login page. Do not change example-backend.")},
	} {
		lines := hookLines(t, runHookOut(t, step.hook, step.payload))
		if len(lines) != 1 {
			t.Fatalf("%s wrote %d lines, want the notice", step.hook, len(lines))
		}
		msg, _ := lines[0]["systemMessage"].(string)
		if !strings.Contains(msg, "goals and constraints are not being extracted") || !strings.Contains(msg, lms.CodeModelNotReady) {
			t.Errorf("%s systemMessage = %q", step.hook, msg)
		}
	}
}
