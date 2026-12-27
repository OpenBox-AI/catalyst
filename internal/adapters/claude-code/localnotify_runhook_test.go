package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

func TestClaudeActionFollowsAcceptedScopeInBothModes(t *testing.T) {
	for _, mode := range []string{devconfig.LocalActionNotify, devconfig.LocalActionBlock} {
		t.Run(mode, func(t *testing.T) {
			core, _ := alignEnv(t)
			t.Setenv(devconfig.EnvContentCapture, "1")
			if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{
				LocalConstraints: &devconfig.LocalConstraintsConfig{Action: mode},
			}); err != nil {
				t.Fatal(err)
			}
			const sid = "accepted-priority"
			w := seedAlignment(t, sid)
			_, err := constraints.Update(goalScope(t, sid, w.root), func(s *constraints.State) error {
				s.Extracted.Goal = constraints.Goal{Text: "work in frontend", Source: constraints.SourceExtracted,
					AreaPaths: []string{"example-fe/**"}, Status: constraints.GoalActive}
				c := constraints.AddConstraint(s, "work on the auth DTO", constraints.SourceCLI)
				_, err := constraints.EditCheck(s, c.ID, constraints.CheckEdit{Allow: []string{w.backendFile}, SetAllow: true, Confirm: true})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			out := runHookOut(t, "PreToolUse", w.backendEdit(sid, "permitted"))
			if core.Hits() == 0 || strings.Contains(out, "Possible violation") || strings.Contains(out, "Possible drift") || strings.Contains(out, `"permissionDecision":"deny"`) {
				t.Fatalf("explicit path permission lost: %s", out)
			}
			// Confirm an independently conflicting restriction. Its denial
			// must now take priority over both the permit and notify mode.
			_, err = constraints.Update(goalScope(t, sid, w.root), func(s *constraints.State) error {
				constraints.SetGoal(s, "review backend authentication")
				_, err := constraints.EditCheck(s, "C-2", constraints.CheckEdit{Confirm: true})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			hits := core.Hits()
			out = runHookOut(t, "PreToolUse", w.backendEdit(sid, "denied"))
			if core.Hits() != hits || !strings.Contains(out, "C-2") || !strings.Contains(out, `"permissionDecision":"deny"`) || strings.Contains(out, "Possible drift from the session goal") {
				t.Fatalf("confirmed restriction did not deny: %s", out)
			}
			if !strings.Contains(out, filepath.Base(w.backendFile)) {
				t.Fatalf("missing affected file: %s", out)
			}
		})
	}
}

func TestLocalNotifyGoalAndConstraintsThroughHook(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		coreBlock    bool
	}{
		{"default notify", "", false},
		{"explicit block", devconfig.LocalActionBlock, false},
		{"notify preserves core block", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := alignEnv(t)
			os.Unsetenv(devconfig.EnvLocalConstraints)
			if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: tc.action}}); err != nil {
				t.Fatal(err)
			}
			if tc.coreBlock {
				url, blocking := serveEvaluate(t, `{"verdict":"block","reason":"organization rule denies this change"}`, 200, 0)
				evalCreds(t, url)
				srv = blocking
			}
			const sid = "notify-through-hook"
			w := seedAlignment(t, sid)
			if _, err := constraints.Update(goalScope(t, sid, w.root), func(s *constraints.State) error {
				s.Extracted.Goal = constraints.Goal{Text: "improve the login page", Source: constraints.SourceExtracted, Status: constraints.GoalActive, Revision: 1, AreaPaths: []string{"example-fe/**"}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			lmstest.GoalScorer(t, func(action string) string {
				if strings.Contains(action, "Read ") && strings.Contains(action, "example-fe/package.json") {
					return "compliant"
				}
				return "insufficient"
			})
			seedModelGoalBreak(t, goalScope(t, sid, w.root), "example-backend/src/auth/login-request.dto.ts")
			out := runHookOut(t, "PreToolUse", w.backendEdit(sid, "notify-tool"))
			if !conformance.ToolDenial(out, "C-2", "C-3", hookflowtest.OnlyCorrected) || srv.Hits() != 0 {
				t.Fatalf("local refusal reached Core or lost its reason: %s", out)
			}
			state, err := constraints.Load(goalScope(t, sid, w.root))
			if err != nil || len(state.Pending) != 0 || state.Drift.PendingQuestion != nil {
				t.Fatalf("delivery created a pending chat approval: %+v, %v", state.Pending, err)
			}
			clean := runHookOut(t, "PreToolUse", preToolPayload(sid, w.root, "Read", "clean", map[string]string{"file_path": filepath.Join(w.root, "example-fe", "package.json")}))
			if srv.Hits() == 0 {
				t.Fatal("the clean action did not reach Core")
			}
			if tc.coreBlock {
				if !strings.Contains(clean, "organization rule") || !strings.Contains(clean, `"permissionDecision":"deny"`) {
					t.Fatalf("independent Core block lost: %s", clean)
				}
			} else if !conformance.ContextOnlyToolAllow(clean) {
				t.Fatalf("clean action did not preserve native permission: %s", clean)
			}
			for _, rec := range srv.Inbox() {
				if strings.Contains(string(rec.Raw), "improve the login page") || strings.Contains(string(rec.Raw), "do not change example-backend") {
					t.Fatalf("local feedback added to request: %s", rec.Raw)
				}
			}
		})
	}
}
