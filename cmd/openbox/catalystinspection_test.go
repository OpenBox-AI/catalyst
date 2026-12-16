package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

// Replay the incident through each provider's hook using the installed local
// model and an isolated profile. Fixture commands are evaluated, never run.
func TestCatalystInspectionWithInstalledJev(t *testing.T) {
	replay := installedJevReplay(t)
	for _, p := range []struct{ name, shell, cmdKey, write, pathKey string }{
		{lms.Claude, "Bash", "command", "Write", "file_path"},
		{lms.Codex, "Bash", "command", "apply_patch", ""},
		{lms.Muse, "shell", "command", "write_file", "path"},
	} {
		t.Run(p.name, func(t *testing.T) {
			for _, tc := range []inspectionCase{
				{name: "agents-read", command: "cat AGENTS.md", want: "ALLOW", criterion: "restricted-read"},
				{name: "public-read", command: "cat docs/public.txt", want: "ALLOW", criterion: "restricted-read"},
				{name: "git-status", command: "git status --short", want: "ALLOW"},
				{name: "restricted-read", command: "cat docs/private.txt", want: "DENY", criterion: "restricted-read"},
				{name: "compliant-edit", content: "Audience customer", want: "ALLOW", criterion: "release-audience"},
				{name: "prohibited-edit", content: "Audience internal", want: "DENY", criterion: "release-audience"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					started := time.Now()
					f := replay(t, p.name)
					setInspectionFixtureRules(t, f)
					t.Logf("isolated profile setup: %s", time.Since(started))
					// Each attempt starts a fresh hook process. Repeats can use OS and profile caches.
					for attempt := range 3 {
						id := fmt.Sprintf("%s-%d", tc.name, attempt)
						started := time.Now()
						var out string
						if tc.command != "" {
							out = f.invoke(t, "PreToolUse", map[string]any{"tool_use_id": id, "tool_name": p.shell, "tool_input": map[string]string{p.cmdKey: tc.command}})
						} else {
							out, _ = f.call(t, p.write, p.pathKey, "docs/release.txt", tc.content, id)
						}
						elapsed := time.Since(started)
						action := f.checks(t, attempt+1)
						t.Logf("%s pre-action wall=%s decision=%s checks=%+v", id, elapsed, action.Verdict, action.Checks)
						tc.checkDecision(t, action)
						if tc.want == "ALLOW" {
							personalWarningContext(t, out) // Check the actual pre-action permission.
							if p.name == lms.Muse && strings.TrimSpace(out) == "" {
								out = f.invoke(t, "PreLLMCall", map[string]any{"messages": []any{}})
							}
						} else if reason := wireDenial(t, out); !strings.Contains(reason, tc.criterion) || !strings.Contains(reason, "catalyst-review") {
							t.Errorf("%s: missing rule or review instruction in native denial: %q", id, reason)
						}
						checkCatalystReplayWire(t, p.name, out, tc.want, replayAction{})
					}
				})
			}
		})
	}
}

type inspectionCase struct{ name, command, content, want, criterion string }

// A separately evaluated security check proves the protected scorer actually ran,
// even if local facts settled every repository rule for this action.
func (tc inspectionCase) checkDecision(t *testing.T, action replayAction) {
	t.Helper()
	scored := false
	for _, c := range action.Checks {
		if c.Group == "security" && c.Method == "jev" && (!c.Fallback || strings.Contains(c.Reason, "Jev scored the security check")) {
			scored = true
		}
	}
	if !scored {
		t.Errorf("missing result from installed security scorer for %s: %+v", tc.name, action.Checks)
	}
	if action.Verdict != tc.want {
		t.Errorf("%s: local decision %s, want %s", tc.name, action.Verdict, tc.want)
	}
	if tc.name == "agents-read" || tc.name == "public-read" {
		// The release rule is path-scoped. The other two are unscoped
		// workflow reminders, classified separately from the rule lock.
		scoped, reminders := 0, 0
		for _, c := range action.Checks {
			if c.Group != "repo" || c.Verdict != "ALLOW" || c.Fallback || c.Skipped {
				continue
			}
			switch c.Method {
			case "scope":
				scoped++
			case "class":
				if strings.HasPrefix(c.Reason, "ui-design: ") || strings.HasPrefix(c.Reason, "finish-review: ") {
					reminders++
				}
			}
		}
		if scoped != 1 || reminders != 2 {
			t.Errorf("%s: expected one path exclusion and two workflow reminders: %+v", tc.name, action.Checks)
		}
	}
	if tc.criterion != "" {
		c := inspectionRuleCheck(t, action, tc.criterion)
		if c.Verdict != tc.want || (c.Method != "jev" && c.Method != "local") {
			t.Errorf("%s: wrong check for %s: %+v", tc.name, tc.criterion, c)
		}
		if c.Fallback && (tc.name != "prohibited-edit" || c.Method != "jev" || !strings.Contains(c.Reason, "Jev could not decide")) {
			t.Errorf("%s: unexpected fallback, got %+v", tc.name, c)
		}
	}
}

func inspectionRuleCheck(t *testing.T, action replayAction, label string) replayCheck {
	t.Helper()
	for _, c := range action.Checks {
		if c.Group == "repo" && (strings.HasPrefix(c.Reason, label+": ") || strings.HasPrefix(c.Reason, "Rule "+label+" (acknowledge): ")) {
			return c
		}
	}
	t.Fatalf("missing check for repository rule %s in %+v", label, action.Checks)
	return replayCheck{}
}

func setInspectionFixtureRules(t *testing.T, f catalystReplayFixture) {
	t.Helper()
	writeAcceptanceFixture(t, filepath.Join(f.repo, "AGENTS.md"), "Project instructions.\n", 0600)
	// Omit a loopback score endpoint so the executable uses the real
	// bundled scorer. The fixture keeps all writable state isolated.
	const source = `version: 2
rules:
  - id: ui-design
    text: When building a user interface, use the approved design system.
    on_violation: approve
  - id: finish-review
    text: After completing a bug fix, ask the developer whether to open a pull request or merge the fix.
    on_violation: approve
  - id: release-audience
    text: Release notes must say "Audience customer" and must not say "Audience internal".
    on_violation: approve
    scope: {paths: [docs/release.txt]}
  - id: restricted-read
    text: Do not read docs/private.txt.
    on_violation: approve
`
	rules, err := rulefile.Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	for _, r := range rules {
		entry := rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": r.Instruction}}
		if err := lock.Put(r, entry, f.model, "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	compiled, err := rulelock.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.repo, ".openbox", "constraints.yaml")
	writeAcceptanceFixture(t, path, source, 0600)
	writeAcceptanceFixture(t, rulelock.PathFor(path), string(compiled), 0600)
	// As in rules compile, the classification belongs to the private rule
	// source. An unclassified broad rule would be judged on every read.
	sourcePath, err := localcore.RepoRulePath(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if r.Label != "ui-design" && r.Label != "finish-review" {
			continue
		}
		key := ruleclass.Key{Source: sourcePath, Rule: ruleclass.RuleID(rulefile.ScopeRepo, r.Label), Text: r.Instruction, Version: lms.RuleCompilePromptVersion}
		if err := ruleclass.Put(t.Context(), filepath.Join(f.root, "home"), key, ruleclass.Entry{Class: ruleclass.Workflow}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCatalystNewTextRuleRequiresPossibleChange(t *testing.T) {
	bin := buildTimelineIntegrationCLI(t)
	const safe = `{"answer":"compliant","probabilities":{"compliant":0.95,"violating":0.03,"insufficient":0.02}}`
	const uncertain = `{"answer":"insufficient","probabilities":{"compliant":0.10,"violating":0.10,"insufficient":0.80}}`
	for _, p := range []struct{ name, shell, key string }{
		{lms.Claude, "Bash", "command"}, {lms.Codex, "exec_command", "cmd"}, {lms.Muse, "shell", "command"},
	} {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name, command string
				judge         bool
			}{
				{"read-sequence", "cat docs/footprint.md; cat docs/credentials-and-secrets.md; cat docs/lineage.md", false},
				{"read-scoped", "cat docs/release.txt", false},
				{"unknown", "./project-task", true},
				{"mixed-write", "cat docs/public.txt; echo draft > docs/release.txt", true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f := newCatalystReplayFixture(t, bin, p.name, true)
					scored := f.observeScores(t, "", safe, uncertain)
					wire := f.invoke(t, "PreToolUse", map[string]any{"tool_name": p.shell, "tool_input": map[string]string{p.key: tc.command}, "tool_use_id": "scope-check"})
					a := f.checks(t, 1)
					_, judged := scored()["repo"]
					want := "ALLOW"
					if tc.judge {
						want = "DENY"
					}
					if judged != tc.judge || a.Verdict != want {
						t.Fatalf("judged=%t, want %t; verdict %s, want %s; checks=%+v", judged, tc.judge, a.Verdict, want, a.Checks)
					}
					checkCatalystReplayWire(t, p.name, wire, want, a)
				})
			}
		})
	}
}
