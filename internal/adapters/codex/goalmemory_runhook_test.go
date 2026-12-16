package codex

import (
	"encoding/json"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func goalSeed(t *testing.T, sid string) {
	t.Helper()
	rev, err := constraints.QueuePrompt(goalScope(t, sid, "/tmp"), "Rework the OpenBox login page to follow the OpenBox Design System. Do not make any changes on example-backend, only work on frontend code.")
	if err != nil {
		t.Fatal(err)
	}
	if !constraints.ApplyExtraction(goalScopeOf(t, sid), rev, lms.ExtractResult{
		Revision: rev, Op: lms.GoalReplace, Goal: "rework the OpenBox login page",
		NewConstraints: []string{"follow the OpenBox design system", "do not change example-backend", "only work on frontend code"},
	}) {
		t.Fatal("seed extraction not applied")
	}
}

// A requested continuation re-tells the goal. Codex's clear may keep
// the session id or mint a new one (not yet measured): both are covered, the
// kept id by loading the state, a new id by the single-candidate adoption.
func TestSessionStart_InjectsAllSources_Codex(t *testing.T) {
	cases := []struct{ source, sid, sealed string }{
		{"startup", "thr-startup", ""},
		{"resume", "thr-resume", ""},
		{"compact", "thr-compact", ""},
		{"clear", "thr-clear-kept", "thr-clear-kept"},
		{"clear", "thr-clear-new", "thr-clear-old"},
	}
	for _, c := range cases {
		t.Run(c.sid, func(t *testing.T) {
			setHookEnv(t)
			serveVerdict(t, `{"verdict":"allow"}`)
			t.Setenv(devconfig.EnvLocalConstraints, "1")
			if c.sealed == "" {
				goalSeed(t, c.sid)
			} else {
				goalSeed(t, c.sealed)
				runHook(t, "UserPromptSubmit", standInPrompt(c.sealed, "/tmp", "OpenBox continue after clear"))
				if out, _ := runHook(t, "SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"`+c.sealed+`","cwd":"/tmp","reason":"other"}`); out != "" {
					t.Fatalf("SessionEnd wrote %q", out)
				}
			}
			out, _ := runHook(t, "SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+c.sid+`","cwd":"/tmp","source":"`+c.source+`"}`)
			lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
			if len(lines) != 1 {
				t.Fatalf("%d stdout lines, want 1: %q", len(lines), out)
			}
			var m struct {
				HookSpecificOutput struct {
					HookEventName     string `json:"hookEventName"`
					AdditionalContext string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
				SystemMessage *string `json:"systemMessage"`
			}
			if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
				t.Fatalf("stdout not JSON: %v %q", err, out)
			}
			if m.HookSpecificOutput.HookEventName != "SessionStart" || m.SystemMessage != nil {
				t.Fatalf("line = %s", lines[0])
			}
			for _, want := range []string{"rework the OpenBox login page", "\nC-1 \"follow the OpenBox design system\"", "\nC-3 \"only work on frontend code\""} {
				if !strings.Contains(m.HookSpecificOutput.AdditionalContext, want) {
					t.Fatalf("context missing %q: %q", want, m.HookSpecificOutput.AdditionalContext)
				}
			}
		})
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
