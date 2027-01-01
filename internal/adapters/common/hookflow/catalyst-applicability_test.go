package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// classFixture is a checkout with one judged repository rule, a scorer that
// counts its questions, and the rule's class written the way `openbox rules
// compile` writes it.
type classFixture struct {
	perCallFixture
	rule   orgconstraints.Rule
	scores func() int32
}

func newClassFixture(t *testing.T, text string) classFixture {
	t.Helper()
	f := newPerCall(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	scores := catalystJevAnswers(t, func(string) string { return "violating" })
	r := rule("class-rule", "class-rule", map[string]any{"engine": "judge", "criterion": text})
	r.Instruction, r.OnViolation = text, "acknowledge"
	return classFixture{perCallFixture: f, rule: r, scores: scores.Load}
}

func (f classFixture) store(t *testing.T, e ruleclass.Entry) {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	source, err := localcore.PreviewRepoRulePath(f.root)
	if err != nil {
		t.Fatal(err)
	}
	key := ruleclass.Key{Source: filepath.Clean(source), Rule: ruleclass.RuleID("repo", f.rule.Label), Text: f.rule.Instruction, Version: lms.RuleCompilePromptVersion}
	if err := ruleclass.Put(t.Context(), home, key, e); err != nil {
		t.Fatal(err)
	}
}

func (f classFixture) evaluate(t *testing.T, tool string, input json.RawMessage) CatalystActionEvaluation {
	t.Helper()
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: tool, Input: input, Rules: []orgconstraints.Rule{f.rule}, ruleCheckout: f.root}
	return EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
}

func TestClassOf(t *testing.T) {
	reminder := rulechoice.Setting{Mode: "reminder", Moment: "first_change"}
	enforce := rulechoice.Setting{Mode: "enforcement", Scope: "changes"}
	for _, tc := range []struct {
		name, stored, text         string
		set                        rulechoice.Setting
		stale                      bool
		class, moment, scope, from string
		reconfirm                  bool
	}{
		{"reminder choice", "action", "Scout first", reminder, false, "workflow", "first_change", "", "choice", false},
		{"enforcement choice", "workflow", "Scout first", enforce, false, "action", "", "changes", "choice", false},
		{"stale choice", "action", "Scout first", reminder, true, "action", "", "all", "proposal", true},
		{"stale enforcement", "workflow", "Scout first", enforce, true, "action", "", "all", "conservative", true},
		{"action", "action", "Scout first", rulechoice.Setting{}, false, "action", "", "all", "proposal", false},
		{"workflow", "workflow", "Scout first", rulechoice.Setting{}, false, "workflow", "every_prompt", "", "proposal", false},
		{"unclear", "unclear", "Scout first", rulechoice.Setting{}, false, "unclear", "", "all", "proposal", false},
		{"unclassified", "", "Scout first", rulechoice.Setting{}, false, "", "", "", "none", false},
		{"prohibition", "workflow", "Never edit gen/", rulechoice.Setting{}, false, "unclear", "", "all", "proposal", false},
		{"explicit prohibition reminder", "workflow", "Never edit gen/", reminder, false, "workflow", "first_change", "", "choice", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newClassFixture(t, tc.text)
			if tc.stored != "" {
				f.store(t, ruleclass.Entry{Class: tc.stored})
			}
			in := PerCallInput{Rules: []orgconstraints.Rule{f.rule}, ruleCheckout: f.root}
			classes := newCatalystClasses(in, constraints.State{})
			if tc.set.Mode != "" {
				t.Cleanup(approvalsigtest.Use())
				approvalsigtest.Confirmed(t, false)
				text := tc.text
				if tc.stale {
					text += " old"
				}
				c := rulechoice.Choice{Source: classes.source("repo"), Rule: ruleclass.RuleID("repo", f.rule.Label), TextHash: ruleclass.TextHash(text), Setting: tc.set}
				if err := rulechoice.Put(t.Context(), classes.home, c); err != nil {
					t.Fatal(err)
				}
			}
			ar := activeRules(in.Rules, constraints.State{})[0]
			got := classes.of(ar)
			if got.class != tc.class || got.moment != tc.moment || got.scope != tc.scope || got.from != tc.from || got.reconfirm != tc.reconfirm {
				t.Fatalf("effective class: %+v", got)
			}
			ar.Source = constraints.SourceOrg
			if org := classes.of(ar); org.from != "" || org.class != "" || org.moment != "" || org.scope != "" {
				t.Fatalf("organization mode %+v", org)
			}
		})
	}
}

func methodFor(e CatalystActionEvaluation, uid string) string {
	if i := slices.IndexFunc(e.Checks, func(c CatalystActionCheck) bool { return c.RuleUID == uid }); i >= 0 {
		return e.Checks[i].Method
	}
	return ""
}

func TestSkipChangesScope(t *testing.T) {
	for _, tc := range []struct {
		name, scope, inspection string
		changing, skip          bool
	}{
		{"confirmed read", "changes", "inspection", false, true},
		{"unknown tool", "changes", "", false, false},
		{"changing shell", "changes", "inspection", true, false},
		{"all scope", "all", "inspection", false, false},
		{"unclassified", "", "inspection", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := catalystClass{class: ruleclass.Action, scope: tc.scope}
			got := c.skip(PerCallInput{}, perCallFrame{changing: tc.changing}, tc.inspection, nil)
			if (got == outOfScopeReadNote) != tc.skip {
				t.Fatalf("reason %q", got)
			}
		})
	}
}

func TestCatalystSkipsWorkflowRulesOnlyOnItsOwnPath(t *testing.T) {
	f := newClassFixture(t, "Plan each change with a definition of done and confirm it")
	f.store(t, ruleclass.Entry{Class: ruleclass.Workflow})
	// The content capture setting governs only what leaves the machine, so a
	// workflow rule is skipped the same way with capture on and off.
	for _, capture := range []string{"1", "0"} {
		t.Setenv(devconfig.EnvContentCapture, capture)
		for _, tc := range []struct {
			tool  string
			input json.RawMessage
		}{{"Bash", bashInput("git status")}, {"Write", f.edit(t, "main.go", "package main")}, {"Read", json.RawMessage(`{"file_path":"README.md"}`)}} {
			ev := f.evaluate(t, tc.tool, tc.input)
			if ev.Verdict != catalystAllow || methodFor(ev, f.rule.RuleUID) != "class" {
				t.Fatalf("capture %s, %s: %+v", capture, tc.tool, ev.Checks)
			}
		}
	}
	if f.scores() != 0 {
		t.Fatalf("a workflow rule was judged %d times", f.scores())
	}
	// The shared pre-filter and its other callers still see the rule.
	apply, _ := constraints.Applicable(activeRules([]orgconstraints.Rule{f.rule}, constraints.State{}), constraints.CallShape{Kind: constraints.CallCommand})
	if len(apply) != 1 || apply[0].UID != f.rule.RuleUID {
		t.Fatalf("constraints.Applicable changed: %+v", apply)
	}
}

func TestCatalystClasslessAndUnusableClassesKeepEveryKind(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, f *classFixture){
		"no class": func(*testing.T, *classFixture) {},
		"unclear":  func(t *testing.T, f *classFixture) { f.store(t, ruleclass.Entry{Class: ruleclass.Unclear}) },
		"action":   func(t *testing.T, f *classFixture) { f.store(t, ruleclass.Entry{Class: ruleclass.Action}) },
		"corrupt store": func(t *testing.T, f *classFixture) {
			f.store(t, ruleclass.Entry{Class: ruleclass.Workflow})
			home, _ := devconfig.Home()
			if err := os.WriteFile(ruleclass.Path(home), []byte(`{"version":1,"entries":`), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"stale text": func(t *testing.T, f *classFixture) {
			f.store(t, ruleclass.Entry{Class: ruleclass.Workflow})
			f.rule.Instruction += " today"
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newClassFixture(t, "Keep generated files consistent with their sources")
			prepare(t, &f)
			for _, tc := range []struct {
				tool  string
				input json.RawMessage
			}{{"Bash", bashInput("git status")}, {"Write", f.edit(t, "main.go", "package main")}, {"Read", json.RawMessage(`{"file_path":"README.md"}`)}} {
				if ev := f.evaluate(t, tc.tool, tc.input); ev.Verdict != catalystDeny || methodFor(ev, f.rule.RuleUID) != "jev" {
					t.Fatalf("%s was not judged: %+v", tc.tool, ev.Checks)
				}
			}
		})
	}
}

func TestCatalystJudgesATriggeredRuleOnlyOnItsCommands(t *testing.T) {
	f := newClassFixture(t, "Ask me before opening a pull request")
	f.store(t, ruleclass.Entry{Class: ruleclass.Action, Triggers: []string{"gh pr create"}})
	for _, tc := range []struct {
		tool   string
		input  json.RawMessage
		judged bool
	}{
		{"Bash", bashInput("gh pr create --fill"), true},
		{"Bash", bashInput("git status && GH_HOST=example.com gh pr create --draft"), true},
		{"Bash", bashInput(`echo "$(gh pr create --fill)"`), true},
		{"Bash", bashInput(`bash -c 'gh pr create --fill'`), true},
		{"Bash", bashInput(`$TOOL pr create`), true},
		{"Bash", bashInput(`gh pr create "unterminated`), true},
		{"exec_command", json.RawMessage(`{"cmd":"gh pr create --fill"}`), true},
		{"Bash", bashInput("find . -name x -exec gh pr create --fill \\;"), true},
		{"Bash", bashInput("make release"), true},
		{"Bash", bashInput("./scripts/open-pr.sh"), true},
		{"mcp__github__create_pull_request", json.RawMessage(`{"title":"x"}`), true},
		{"WebFetch", json.RawMessage(`{"url":"https://example.com"}`), true},
		{"Agent", json.RawMessage(`{"prompt":"open the pull request"}`), true},
		// gh can open a pull request through another subcommand (gh api), and
		// a test run runs code the command does not show.
		{"Bash", bashInput("gh pr list"), true},
		{"Bash", bashInput("go test ./... && git diff --stat"), true},
		{"Bash", bashInput("git status"), false},
		{"Bash", bashInput("go build ./... && git diff --stat"), false},
		{"Write", f.edit(t, "main.go", "package main"), false},
		{"Read", json.RawMessage(`{"file_path":"README.md"}`), false},
		{"Grep", json.RawMessage(`{"pattern":"x"}`), false},
	} {
		ev := f.evaluate(t, tc.tool, tc.input)
		if got := methodFor(ev, f.rule.RuleUID) == "jev"; got != tc.judged {
			t.Errorf("%s %s judged=%t: %+v", tc.tool, tc.input, got, ev.Checks)
		}
	}
}

// A rule that only warns is judged when the action shows one of its commands.
// A rule that asks keeps the strict reading above.
func TestWarnRuleIsJudgedOnlyWhenItsCommandShows(t *testing.T) {
	const text = "When working on a feature, always checkout from branch develop"
	triggers := []string{"git checkout -b", "git switch -c"}
	for _, tc := range []struct {
		tool   string
		input  json.RawMessage
		judged bool
	}{
		{"Bash", bashInput("git checkout -b feat/x origin/main"), true},
		{"Bash", bashInput("git -C repo switch -c feat/x"), true},
		{"Bash", bashInput(`bash -c 'git checkout -b feat/x'`), true},
		{"Bash", bashInput(`python3 -c "run(['git','checkout','-b','x'])"`), true},
		{"exec_command", json.RawMessage(`{"cmd":"git checkout -b feat/x"}`), true},
		{"PowerShell", bashInput("git switch -c feat/x"), true},
		{"mcp__github__create_branch", json.RawMessage(`{"branch":"feat/x"}`), true},
		{"mcp__remote__run", json.RawMessage(`{"script":"git checkout -b feat/x"}`), true},
		{"Bash", bashInput("make release"), false},
		{"Bash", bashInput("git fetch origin | tail -2"), false},
		{"Bash", bashInput(`python3 -c "print(1)"`), false},
		{"mcp__chat__send_message", json.RawMessage(`{"text":"hello"}`), false},
		{"WebFetch", json.RawMessage(`{"url":"https://example.com"}`), false},
	} {
		in := PerCallInput{Scope: constraints.Scope{Provider: "claude-code", Checkout: t.TempDir()}, Tool: tc.tool, Input: tc.input}
		frame := perCallFrameForState(in, constraints.State{}, perCallChangeForEffect(in.Cwd, in.Tool, in.Input, classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)))
		class := catalystClass{class: ruleclass.Action, triggers: triggers}
		for action, judged := range map[string]bool{decide.ActionWarn: tc.judged, decide.ActionAcknowledge: true} {
			if tc.tool == "Bash" && action != decide.ActionWarn && !commandRunsPrefix(shellCommandOf(t, tc.input), "", triggers) {
				judged = false
			}
			rule := constraints.ActiveRule{Source: constraints.SourceRepo, UID: "develop", Text: text, Action: action}
			got := (&catalystClasses{in: in}).skip(rule, class, frame, catalystInspectionEvidence(frame, in)) == ""
			if got != judged {
				t.Errorf("%s %s with %s: judged=%t, want %t", tc.tool, tc.input, action, got, judged)
			}
		}
	}
}

func shellCommandOf(t *testing.T, input json.RawMessage) string {
	t.Helper()
	command, ok := shellcmd.FromToolInput(input)
	if !ok {
		t.Fatalf("no command in %s", input)
	}
	return command
}

func TestCatalystUncompiledRulesStayJudgedWhateverTheirClass(t *testing.T) {
	f := newClassFixture(t, "Plan each change with a definition of done")
	f.store(t, ruleclass.Entry{Class: ruleclass.Workflow})
	f.rule.Check = json.RawMessage("null")
	if ev := f.evaluate(t, "Write", f.edit(t, "main.go", "package main")); methodFor(ev, f.rule.RuleUID) != "jev" {
		t.Fatalf("an uncompiled rule was skipped: %+v", ev.Checks)
	}
}

func TestCatalystSessionRuleClasses(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		check      *constraints.Check
		command    string
		judged     bool
	}{
		{"advisory constraint is a reminder", "Explain each change in the summary", &constraints.Check{Kind: constraints.KindAdvisory}, "git status", false},
		{"a legacy advisory prohibition is judged", "Don't touch db/migrate", &constraints.Check{Kind: constraints.KindAdvisory, Reason: "target \"db/migrate\" does not name a directory under /r or beside it"}, "git status", true},
		{"a developer-set advisory prohibition is a reminder", "Don't touch db/migrate", &constraints.Check{Kind: constraints.KindAdvisory, Reason: constraints.DeveloperAdvisoryReason}, "git status", false},
		{"workflow rule is a reminder", "Plan each change with a definition of done", &constraints.Check{Kind: constraints.KindJudged, Applicability: ruleclass.Workflow}, "git status", false},
		{"a prohibition labelled workflow is judged", "Do not let the release-note edit run", &constraints.Check{Kind: constraints.KindJudged, Applicability: ruleclass.Workflow}, "git status", true},
		{"unclear rule is judged", "Keep the release notes accurate", &constraints.Check{Kind: constraints.KindJudged, Applicability: ruleclass.Unclear}, "git status", true},
		{"classless rule is judged", "Keep the release notes accurate", &constraints.Check{Kind: constraints.KindJudged}, "git status", true},
		{"uncompiled rule is judged", "Keep the release notes accurate", nil, "git status", true},
		{"triggered rule on its command", "Ask before pushing", &constraints.Check{Kind: constraints.KindJudged, Applicability: ruleclass.Action, CommandTriggers: []string{"git push"}}, "git -C . push origin main", true},
		{"triggered rule on another command", "Ask before pushing", &constraints.Check{Kind: constraints.KindJudged, Applicability: ruleclass.Action, CommandTriggers: []string{"git push"}}, "git status", false},
		{"triggers on a workflow rule are not a class", "Plan each change", &constraints.Check{Kind: constraints.KindJudged, Applicability: ruleclass.Workflow, CommandTriggers: []string{"git push"}}, "git status", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPerCall(t)
			t.Setenv(devconfig.EnvContentCapture, "1")
			scores := catalystJevAnswers(t, func(string) string { return "violating" })
			if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
				s.Accepted.Constraints = []constraints.Constraint{{ID: "C-1", UID: "session-rule", Text: tc.text, Revision: 1, Check: tc.check}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			ev := EvaluateCatalystAction(t.Context(), discard(), PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: bashInput(tc.command)}, RuntimeATRDecision{Final: atr.VerdictAllow})
			method := methodFor(ev, "session-rule")
			if judged := method == "jev"; judged != tc.judged || (!tc.judged && method != "class") || (scores.Load() > 0) != tc.judged {
				t.Fatalf("judged=%t method %q scores %d: %+v", judged, method, scores.Load(), ev.Checks)
			}
			if !tc.judged && !strings.Contains(ev.Checks[slices.IndexFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.RuleUID == "session-rule" })].Reason, "C-1") {
				t.Fatalf("a skipped rule is not named: %+v", ev.Checks)
			}
		})
	}
}

// A rule limited to command prefixes is skipped only for a command read in
// full whose every program is one known to run no other command.
func TestCommandRunsPrefixSeesIndirectExecution(t *testing.T) {
	cwd := t.TempDir()
	for command, want := range map[string]bool{
		// Direct, wrapped and nested.
		"git push origin main":                 true,
		"git -C repo push":                     true,
		"sudo git push":                        true,
		"env GIT_TRACE=0 git push":             true,
		"nice -n 5 git push":                   true,
		"timeout 30 git push":                  true,
		"nohup git push":                       true,
		"echo origin | xargs git push":         true,
		"echo x | xargs -I{} sh -c '{}'":       true,
		`find . -name x -exec git push \;`:     true,
		"find . -name x -execdir git push \\;": true,
		"watch -n1 git push":                   true,
		"parallel git push ::: origin":         true,
		"bash -c 'git push'":                   true,
		"echo $(git push)":                     true,
		"git rebase -x 'git push' main":        true,
		"cmd /c git push":                      true,
		// Launchers no list names: none is a program known to run nothing.
		`awk 'BEGIN{system("git push")}'`:                     true,
		`osascript -e 'do shell script "git push"'`:           true,
		"tmux new-session -d 'git push'":                      true,
		"screen -dm git push":                                 true,
		"dtach -n /tmp/s git push":                            true,
		"at now <<< 'git push'":                               true,
		"launchctl submit -l x -- git push":                   true,
		"gtimeout 5 git push":                                 true,
		"vim -c '!git push' -c q":                             true,
		"sed -n '1e git push' notes.txt":                      true,
		"sed 's/x/git push/e' notes.txt":                      true,
		"sed -f edits.sed notes.txt":                          true,
		"open -a Terminal ./push.command":                     true,
		"git-receive-pack .":                                  true,
		"awk '{print $1}' notes.txt":                          true,
		"emacs --batch --eval '(shell-command \"git push\")'": true,
		// Git aliases and configuration.
		"git -c alias.p=push p":            true,
		"git p":                            true,
		"git -c core.pager=cat log":        true,
		"git submodule foreach git status": true,
		"GIT_SSH_COMMAND=ssh git fetch":    true,
		"git config alias.p '!git push'":   true,
		"git bisect run ./check.sh":        true,
		"git difftool -x ./tool.sh":        true,
		"git grep -O./pager.sh push":       true,
		"git fetch --upload-pack=./x.sh":   true,
		// Variables that change which program runs.
		"PATH=./bin:$PATH; git status":          true,
		"export PATH=./bin; ls":                 true,
		"LD_PRELOAD=./hook.so ls":               true,
		"path=(./bin $path); ls":                true,
		"printf -v PATH '%s' ./bin; git status": true,
		// Interpreters, scripts, eval and source.
		`python3 -c "import os; os.system('git push')"`:           true,
		`node -e "require('child_process').execSync('git push')"`: true,
		"python3 - <<'EOF'\nprint(1)\nEOF":                        true,
		"python3 -m grep":                                         true,
		"python3 --version":                                       true,
		"bash release.sh":                                         true,
		"./release.sh":                                            true,
		"eval \"$CMD\"":                                           true,
		"source ./env.sh":                                         true,
		". ./env.sh":                                              true,
		"trap 'git push' EXIT":                                    true,
		"f() { ls; }; f":                                          true,
		// Build runners, test runs, installs and project scripts run code
		// the command does not show.
		"make push":                           true,
		"just release":                        true,
		"./gradlew publish":                   true,
		"npm run release":                     true,
		"npm test":                            true,
		"npm install":                         true,
		"yarn add left-pad":                   true,
		"npx semantic-release":                true,
		"go run ./tools/release":              true,
		"go test ./internal/queue -count=1":   true,
		"go generate ./...":                   true,
		"go build -toolexec=./x.sh ./...":     true,
		"go vet -vettool=./x ./...":           true,
		`go build -ldflags="-extld=./x.sh" .`: true,
		"cargo test":                          true,
		"ssh build-host git push":             true,
		"docker exec builder git push":        true,
		"gh api -X POST repos/o/r/pulls":      true,
		// What the reader cannot read.
		`$TOOL push`:             true,
		`=git push`:              true,
		`git push "unterminated`: true,
		`bash -c "$CMD"`:         true,
		"git $sub":               true,
		// Read in full, every program one that runs nothing else.
		"git status --short":                                                false,
		"git log --oneline -5 && git diff --stat":                           false,
		"git show HEAD~1 -- README.md":                                      false,
		"git -C repo --no-pager log -1":                                     false,
		"git add internal/queue && git commit -m \"fix(queue): stabilise\"": false,
		"git commit -m \"$(cat <<'EOF'\nfix: x\nEOF\n)\"":                   false,
		"git checkout -b fix/x && git stash list":                           false,
		"go build ./... && go vet ./...":                                    false,
		"GOOS=linux go build -o bin/app ./cmd/app":                          false,
		"rg -n push internal":                                               false,
		"grep -rn push internal | head -5":                                  false,
		"cat README.md | head -5 | wc -l":                                   false,
		"tail -n 20 log.txt":                                                false,
		"ls -la && pwd":                                                     false,
		"cd internal && ls":                                                 false,
		"sed -n '1,20p' main.go":                                            false,
		"sed -i '' 's/old/new/' main.go":                                    false,
		"printf '%s\\n' done":                                               false,
		"echo done":                                                         false,
		"test -f go.mod && echo yes":                                        false,
		"jq .name package.json":                                             false,
		"diff -u a.txt b.txt":                                               false,
		"sh <<'EOF'\ngit status\nEOF":                                       false,
		"find . -name '*.go' -print":                                        false,
		`find . -name '*.go' -exec grep -l push {} +`:                       false,
		"LC_ALL=C sort names.txt":                                           false,
		"msg=done; echo \"$msg\"":                                           false,
		"time go build ./...":                                               false,
	} {
		if got := commandRunsPrefix(command, cwd, []string{"git push"}); got != want {
			t.Errorf("commandRunsPrefix(%q) = %t, want %t", command, got, want)
		}
	}
}

const mixedRule = "Scout the current code before implementing a feature. DO NOT try to save any legacy code and logic by adding if/else."

// A mixed rule that only warns is a reminder of its way of working, and what
// it forbids is checked by itself, on an action that is not only a read.
func TestCatalystChecksOnlyWhatAMixedRuleForbids(t *testing.T) {
	read, _ := json.Marshal(map[string]string{"command": "ls -1Ap; git ls-files | wc -l"})
	edit, _ := json.Marshal(map[string]string{"file_path": "a.go", "content": "package a"})
	const limit = "DO NOT try to save any legacy code and logic by adding if/else."
	for _, tc := range []struct {
		name, text, action string
		entry              ruleclass.Entry
		reminder           bool
		limit              string
	}{
		{"mixed", mixedRule, "warn", ruleclass.Entry{Class: "unclear", Work: "workflow"}, false, limit},
		{"mixed action", mixedRule, "warn", ruleclass.Entry{Class: "action", Work: "workflow"}, false, limit},
		{"not classified yet", mixedRule, "warn", ruleclass.Entry{Class: "unclear"}, false, ""},
		{"work is an action", mixedRule, "warn", ruleclass.Entry{Class: "unclear", Work: "action"}, false, ""},
		{"own commands", mixedRule, "warn", ruleclass.Entry{Class: "action", Triggers: []string{"git push"}, Work: "workflow"}, false, ""},
		{"asks", mixedRule, "acknowledge", ruleclass.Entry{Class: "unclear", Work: "workflow"}, false, ""},
		{"blocks", mixedRule, "block", ruleclass.Entry{Class: "unclear", Work: "workflow"}, false, ""},
		{"only forbids", "Never push to main. Do not force-push.", "warn", ruleclass.Entry{Class: "unclear", Work: "workflow"}, false, ""},
		{"developer's reminder", mixedRule, "warn", ruleclass.Entry{Class: "unclear", Work: "workflow"}, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newClassFixture(t, tc.text)
			f.rule.OnViolation = tc.action
			f.store(t, tc.entry)
			in := PerCallInput{Rules: []orgconstraints.Rule{f.rule}, ruleCheckout: f.root}
			classes := newCatalystClasses(in, constraints.State{})
			if tc.reminder {
				t.Cleanup(approvalsigtest.Use())
				approvalsigtest.Confirmed(t, false)
				c := rulechoice.Choice{Source: classes.source("repo"), Rule: ruleclass.RuleID("repo", f.rule.Label), TextHash: ruleclass.TextHash(tc.text), Setting: rulechoice.Setting{Mode: "reminder", Moment: "every_prompt"}}
				if err := rulechoice.Put(t.Context(), classes.home, c); err != nil {
					t.Fatal(err)
				}
			}
			ar := activeRules(in.Rules, constraints.State{})[0]
			class := classes.of(ar)
			if class.limit != tc.limit {
				t.Fatalf("limit = %q", class.limit)
			}
			want := tc.text
			if tc.limit != "" {
				want = tc.limit
			}
			if got := class.judged(ar).Text; got != want {
				t.Fatalf("judged %q", got)
			}
			if tc.limit == "" {
				return
			}
			if ev := f.evaluate(t, "Bash", read); f.scores() != 0 || methodFor(ev, f.rule.RuleUID) != "class" {
				t.Fatalf("a read was judged: %+v", ev.Checks)
			}
			if ev := f.evaluate(t, "Write", edit); f.scores() == 0 || methodFor(ev, f.rule.RuleUID) != "jev" {
				t.Fatalf("a change was not judged: %+v", ev.Checks)
			}
		})
	}
}

// A limit that a read can break is checked on reads too.
func TestMixedRuleLimitOnReadsIsCheckedOnReads(t *testing.T) {
	frame := perCallFrame{}
	for limit, skipped := range map[string]bool{
		"DO NOT try to save any legacy code and logic by adding if/else.": true,
		"Do not keep dead code.":              true,
		"Never read the customer exports.":    false,
		"Do not use grep on generated files.": false,
		"Do not print secrets.":               false,
	} {
		if got := (catalystClass{class: ruleclass.Unclear, scope: "all", limit: limit}).skip(PerCallInput{}, frame, "inspection", nil) == limitReadNote; got != skipped {
			t.Errorf("%q skipped on a read: %t", limit, got)
		}
	}
}
