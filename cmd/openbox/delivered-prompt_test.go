package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// rowWhileReading answers the extraction as the model would, and writes the
// prompt's transcript row first: Claude Code saves it only after the prompt
// hook returned, so it is never there when the hook runs.
type rowWhileReading struct {
	res   lms.ExtractResult
	write func()
}

func (e rowWhileReading) Extract(_ context.Context, _ lms.Session, p lms.ExtractPayload) (lms.ExtractResult, error) {
	e.write()
	r := e.res
	r.Revision = p.Revision
	return r, nil
}

// The brief that opens a side session has no tag, so the prompt hook cannot
// tell it from the developer's words. Claude Code's transcript says who wrote
// it, and that is read before the prompt's goal and rules are applied.
func TestExtractionLeavesOutAPromptAnotherSessionWrote(t *testing.T) {
	const (
		session = "e624c61d-bf65-4032-b7ce-f2ffc7f0f764"
		prompt  = "Fix the header. Do not edit anything under docs/."
		goal    = "Fix the header"
		rule    = "Do not edit anything under docs/"
	)
	for _, tc := range []struct {
		name, origin string
		applied      bool
	}{
		{"brief written by the app for another session", `"turnOrigin":"host_synthetic",`, false},
		{"message from a peer session", `"turnOrigin":"peer",`, false},
		{"typed by the developer", `"turnOrigin":"human","origin":{"kind":"human"},"hostSaysNotTyped":true,`, true},
		{"a client that records no origin", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateHome(t)
			if err := lms.SaveInference(lms.InferenceConfig{Default: lms.BuiltinPair(lms.Codex)}); err != nil {
				t.Fatal(err)
			}
			claude := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", claude)
			scope := goalScope(t, session, t.TempDir())
			rev, err := constraints.QueueIntent(scope, "prompt-1", prompt, prompt, constraints.IntentSourcePrompt, false)
			if err != nil {
				t.Fatal(err)
			}
			previous := lmsExtractor
			t.Cleanup(func() { lmsExtractor = previous })
			lmsExtractor = func(*log.Logger) constraints.Extractor {
				return rowWhileReading{
					res: lms.ExtractResult{Op: lms.GoalReplace, Goal: goal, NewConstraints: []string{rule}},
					write: func() {
						dir := filepath.Join(claude, "projects", "-work-app")
						if err := os.MkdirAll(dir, 0o700); err != nil {
							t.Fatal(err)
						}
						row := fmt.Sprintf(`{"type":"user",%s"promptId":"prompt-1","sessionId":%q,"isSidechain":false,"message":{"role":"user","content":%q}}`, tc.origin, session, prompt)
						if err := os.WriteFile(filepath.Join(dir, session+".jsonl"), []byte(row+"\n"), 0o600); err != nil {
							t.Fatal(err)
						}
					},
				}
			}
			a, _, errb := testApp(nil)
			if code := a.run([]string{"lms", "extract", "--tool", "claude-code", "--agent", scope.AgentID, "--checkout", scope.Checkout,
				"--session", session, "--revision", fmt.Sprint(rev)}); code != exitOK {
				t.Fatalf("exit %d: %s", code, errb.String())
			}
			s, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			var rules []string
			for _, c := range s.AllConstraints() {
				rules = append(rules, c.Text)
			}
			got := s.EffectiveGoal().Text == goal && strings.Join(rules, "|") == rule
			none := s.EffectiveGoal().Text == "" && len(rules) == 0
			if tc.applied && !got || !tc.applied && !none {
				t.Errorf("goal %q, rules %q; want applied=%t", s.EffectiveGoal().Text, rules, tc.applied)
			}
			if s.PendingExtraction != nil {
				t.Errorf("the prompt is still waiting to be read: %+v", s.PendingExtraction)
			}
			if !tc.applied && s.FirstPrompt != "" {
				t.Errorf("kept as the developer's first prompt: %q", s.FirstPrompt)
			}
		})
	}
}
