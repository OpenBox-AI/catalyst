package codex

import (
	"os"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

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
				srv = serveVerdictServer(t, `{"verdict":"block","reason":"organization rule denies this change"}`)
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
				if strings.Contains(action, "ls example-fe/src") {
					return "compliant"
				}
				return "insufficient"
			})
			seedModelGoalBreak(t, goalScope(t, sid, w.root), "example-backend/src/auth/login-request.dto.ts")
			out, _ := runHook(t, "PreToolUse", w.backendPatch(sid, "notify-tool"))
			if !conformance.ToolDenial(out, "C-2", "C-3", hookflowtest.OnlyCorrected) || srv.Hits() != 0 {
				t.Fatalf("local refusal reached Core or lost its reason: %s", out)
			}
			state, err := constraints.Load(goalScope(t, sid, w.root))
			if err != nil || len(state.Pending) != 0 || state.Drift.PendingQuestion != nil {
				t.Fatalf("delivery created a pending chat approval: %+v, %v", state.Pending, err)
			}
			clean, _ := runHook(t, "PreToolUse", codexPreTool(sid, w.root, "Bash", "clean", map[string]string{"command": "ls example-fe/src"}))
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
