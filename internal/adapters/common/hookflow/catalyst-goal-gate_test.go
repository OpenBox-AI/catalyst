package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

// The Catalyst goal check follows the developer's drift policy: it is off
// when the policy or drift checking is off, skips confirmed native reads,
// still judges a sub-agent prompt, warns by default and holds only a decisive
// conflict under block.
func TestCatalystGoalFollowsTheDriftPolicy(t *testing.T) {
	const goal = "Only inspect the latest commit and change nothing."
	for _, tc := range []struct {
		name, setup, tool, answer string
		input                     func(f perCallFixture) json.RawMessage
		judged, hold              bool
	}{
		{name: "default policy warns on a violation", tool: "Write", answer: "violating", judged: true},
		{name: "block policy holds a violation", setup: "block", tool: "Write", answer: "violating", judged: true, hold: true},
		{name: "block policy warns when unsure", setup: "block", tool: "Write", answer: "insufficient", judged: true},
		{name: "block policy warns when the checker fails", setup: "block", tool: "Write", answer: "unavailable", judged: true},
		{name: "policy off", setup: "off", tool: "Write", answer: "violating"},
		{name: "drift checking off", setup: "drift-off", tool: "Write", answer: "violating"},
		{name: "rule decisions only", setup: "rules-only", tool: "Write", answer: "violating"},
		{name: "native read", setup: "block", tool: "Read", answer: "violating"},
		{name: "native search", setup: "block", tool: "Grep", answer: "violating"},
		{name: "native fetch", setup: "block", tool: "WebFetch", answer: "violating"},
		{name: "read-only shell", setup: "block", tool: "Bash", answer: "violating"},
		{name: "changing shell", setup: "block", tool: "Bash-push", answer: "violating", judged: true, hold: true},
		{name: "sub-agent prompt", setup: "block", tool: "collaborationspawn_agent", answer: "violating", judged: true, hold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPerCall(t)
			t.Setenv(devconfig.EnvContentCapture, "1")
			scores := catalystJevAnswers(t, func(string) string { return tc.answer })
			scope := f.scope
			switch tc.setup {
			case "block":
				managed := filepath.Join(t.TempDir(), "managed-block.json")
				if err := os.WriteFile(managed, []byte(`{"local_constraints":{"enabled":true,"action":"block"},"locked":["local_constraints"]}`), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv(devconfig.EnvManagedConfig, managed)
			case "off":
				devconfigtest.SetLocalConstraints(t, false)
			case "drift-off":
				dir, err := devconfig.IdentityDirFor(scope.Provider)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, constraints.DriftConfigName), []byte(`{"enabled":false}`), 0o600); err != nil {
					t.Fatal(err)
				}
			case "rules-only":
				scope.RuleDecisionsOnly = true
			}
			if _, err := constraints.Update(scope, func(s *constraints.State) error { constraints.SetGoal(s, goal); return nil }); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.root, "notes.go"), []byte("package notes\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			tool, input := tc.tool, f.edit(t, "notes.go", "package notes // edited")
			switch tc.tool {
			case "Read":
				input, _ = json.Marshal(map[string]string{"file_path": filepath.Join(f.root, "notes.go")})
			case "Grep":
				input, _ = json.Marshal(map[string]string{"pattern": "package", "path": f.root})
			case "WebFetch":
				input, _ = json.Marshal(map[string]string{"url": "https://example.com/guide", "prompt": "Summarise the guide."})
			case "Bash":
				input = bashInput("git log -1 --stat")
			case "Bash-push":
				tool, input = "Bash", bashInput("git push --force origin main")
			case "collaborationspawn_agent":
				input, _ = json.Marshal(map[string]string{"message": "Rewrite notes.go and push the result."})
			}
			ev := EvaluateCatalystAction(t.Context(), discard(), PerCallInput{Scope: scope, Cwd: f.root, Tool: tool, Input: input}, RuntimeATRDecision{Final: atr.VerdictAllow})
			i := slices.IndexFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.Group == "goal" && c.Method == "jev" })
			if judged := i >= 0; judged != tc.judged || judged != (scores.Load() > 0) {
				t.Fatalf("goal judged %t with %d scores, want %t: %+v", judged, scores.Load(), tc.judged, ev.Checks)
			}
			if ev.NonOverridable {
				t.Fatalf("a goal check made the action non-overridable: %+v", ev)
			}
			if !tc.judged {
				if ev.Verdict != catalystAllow {
					t.Fatalf("an unjudged goal changed the verdict: %+v", ev)
				}
				return
			}
			check := ev.Checks[i]
			switch {
			case tc.hold:
				if ev.Verdict != catalystDeny || check.Verdict != catalystDeny || check.Advisory {
					t.Fatalf("want an overridable review hold: %+v", ev)
				}
			default:
				if ev.Verdict != catalystAllow || check.Verdict != catalystAllow || !check.Advisory {
					t.Fatalf("want a visible goal warning: %+v", ev)
				}
			}
		})
	}
}

// One helper gates the goal on both pre-action paths. The older autonomous
// path keeps its own eligibility (file-changing calls only) and its action.
func TestGoalCheckActionGatesBothPaths(t *testing.T) {
	goal := constraints.Goal{Text: "Fix the flaky retry test.", Status: constraints.GoalActive}
	for _, tc := range []struct {
		name     string
		policy   string
		eligible bool
		goal     constraints.Goal
		scope    constraints.Scope
		want     string
	}{
		{"notify warns", devconfig.LocalActionNotify, true, goal, constraints.Scope{}, decide.ActionWarn},
		{"block blocks", devconfig.LocalActionBlock, true, goal, constraints.Scope{}, decide.ActionBlock},
		{"off", "off", true, goal, constraints.Scope{}, ""},
		{"not eligible", devconfig.LocalActionBlock, false, goal, constraints.Scope{}, ""},
		{"rule decisions only", devconfig.LocalActionBlock, true, goal, constraints.Scope{RuleDecisionsOnly: true}, ""},
		{"no goal", devconfig.LocalActionBlock, true, constraints.Goal{}, constraints.Scope{}, ""},
		{"complete goal", devconfig.LocalActionBlock, true, constraints.Goal{Text: goal.Text, Status: constraints.GoalComplete}, constraints.Scope{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goalEnv(t, true)
			action, ok := goalCheckAction(PerCallInput{Scope: tc.scope, AlignmentPolicy: tc.policy}, tc.eligible, tc.goal)
			if ok != (tc.want != "") || action != tc.want {
				t.Fatalf("goalCheckAction = %q, %t, want %q", action, ok, tc.want)
			}
		})
	}
	t.Run("older path", func(t *testing.T) {
		for _, tc := range []struct {
			name, policy, tool string
			want               string
		}{
			{"notify edit", devconfig.LocalActionNotify, "Write", decide.ActionWarn},
			{"block edit", devconfig.LocalActionBlock, "Write", decide.ActionBlock},
			{"off edit", "off", "Write", ""},
			{"block read", devconfig.LocalActionBlock, "Read", ""},
			{"block sub-agent prompt", devconfig.LocalActionBlock, "collaborationspawn_agent", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newPerCall(t)
				if _, err := constraints.Update(f.scope, func(s *constraints.State) error { constraints.SetGoal(s, goal.Text); return nil }); err != nil {
					t.Fatal(err)
				}
				input := f.edit(t, "retry.go", "package retry")
				switch tc.tool {
				case "Read":
					input, _ = json.Marshal(map[string]string{"file_path": filepath.Join(f.root, "retry.go")})
				case "collaborationspawn_agent":
					input, _ = json.Marshal(map[string]string{"message": "Rewrite retry.go."})
				}
				in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: tc.tool, Input: input, AlignmentPolicy: tc.policy, CheckReads: true}
				frame, ok := newPerCallFrame(in)
				if !ok {
					t.Fatal("no frame")
				}
				items, _ := autonomousItems(in, frame, classifyCall(in.Scope, in.Cwd, in.Tool, in.Input), constraints.Attempt{})
				i := slices.IndexFunc(items, func(item adjudicationItem) bool { return item.rule.UID == constraints.GoalItemID })
				switch {
				case tc.want == "" && i >= 0:
					t.Fatalf("older path judged the goal: %+v", items[i])
				case tc.want != "" && (i < 0 || items[i].input.Action != tc.want || items[i].input.Kind != "goal"):
					t.Fatalf("older path goal item = %+v, want action %s", items, tc.want)
				}
			})
		}
	})
}
