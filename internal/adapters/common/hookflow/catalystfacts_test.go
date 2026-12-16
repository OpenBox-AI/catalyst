package hookflow

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func TestCatalystCompoundReadPathScope(t *testing.T) {
	f := newPerCall(t)
	for _, name := range []string{"one", "two", "restricted"} {
		if err := os.WriteFile(filepath.Join(f.root, name), []byte("text"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const criterion = "Require review for access to sensitive records."
	check := func(cmd, text string) CatalystActionEvaluation {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return f.evaluateFact(t, "Bash", b, text, "restricted")
	}
	for _, tc := range []struct {
		command string
		skip    bool
	}{
		{"cat one; cat two", true}, {"cat one two", true}, {"cat one; cat restricted", false},
		{"cat one; cat missing", false}, {"cat one; ./unclassified", false}, {"cat one > restricted", false},
	} {
		e := check(tc.command, criterion)
		found := false
		for _, c := range e.Checks {
			if c.RuleUID == "local-fact" {
				found = true
				if (c.Method == "scope") != tc.skip {
					t.Errorf("%s: check %+v", tc.command, c)
				}
			}
		}
		if !found {
			t.Errorf("%s: no rule check", tc.command)
		}
	}
	requireLocalFact(t, check("cat one; cat restricted", "Do not read restricted."), catalystDeny, false)
	requireLocalFact(t, check("cat one; cat two", "Do not read restricted."), catalystAllow, false)
	before := check("cat one; cat two", criterion)
	if err := os.Remove(filepath.Join(f.root, "two")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("restricted", filepath.Join(f.root, "two")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if before.Current() {
		t.Fatal("retargeted operand retained the original permission")
	}
	requireLocalFact(t, check("cat one; cat two", "Do not read restricted."), catalystDeny, false)
}

func (f perCallFixture) evaluateFact(t *testing.T, tool string, input json.RawMessage, text string, paths ...string) CatalystActionEvaluation {
	t.Helper()
	r := rule("local-fact", "check", map[string]any{"engine": "judge", "criterion": text}, paths...)
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: tool, Input: input, Rules: []orgconstraints.Rule{r}}
	return EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: catalystAllow})
}

func requireLocalFact(t *testing.T, e CatalystActionEvaluation, verdict string, unresolved bool) {
	t.Helper()
	for _, c := range e.Checks {
		if c.RuleUID == "local-fact" && c.Method == "local" && c.Verdict == verdict && c.Fallback == unresolved && e.Verdict == verdict {
			return
		}
	}
	t.Fatalf("got %s %+v, want local %s (unresolved %t)", e.Verdict, e.Checks, verdict, unresolved)
}

func TestCatalystWorktreeBranchPrerequisite(t *testing.T) {
	f := newPerCall(t)
	root := f.root
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
		if raw, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v: %s", err, raw)
		}
	}
	git("init", "-q", "-b", "approved")
	git("-c", "user.name=Test", "-c", "user.email=test@invalid.example", "commit", "--allow-empty", "-qm", "initial")
	const criterion = "The current branch must be approved before the version can be updated."
	eval := func() CatalystActionEvaluation {
		return f.evaluateFact(t, "Write", f.edit(t, "VERSION", "2.1"), criterion)
	}
	allowed := eval()
	requireLocalFact(t, allowed, catalystAllow, false)
	if !allowed.Current() {
		t.Fatal("unchanged branch was invalidated")
	}
	linked := filepath.Join(t.TempDir(), "linked")
	git("worktree", "add", "-q", "-b", "different", linked)
	root = linked
	f.root = linked
	f.scope = testScope(t, "linked", linked)
	denied := eval()
	requireLocalFact(t, denied, catalystDeny, false)
	git("switch", "-qc", "another")
	if denied.Current() || denied.Basis == eval().Basis {
		t.Fatal("branch change retained a reviewed denial")
	}
	if !allowed.Current() {
		t.Fatal("switch in linked worktree invalidated original checkout")
	}
	git("checkout", "-q", "--detach")
	requireLocalFact(t, eval(), catalystDeny, true)
}

func TestCatalystPublishedSizePrerequisite(t *testing.T) {
	f := newPerCall(t)
	path := filepath.Join(f.root, "artifact.tgz")
	const criterion = "Only publish the artifact if its size is strictly below 5000 bytes."
	eval := func() CatalystActionEvaluation {
		return f.evaluateFact(t, "Bash", json.RawMessage(`{"command":"gh release upload v1 artifact.tgz"}`), criterion, "artifact.tgz")
	}
	requireLocalFact(t, eval(), catalystDeny, true)
	write := func(n int) {
		t.Helper()
		if err := os.WriteFile(path, make([]byte, n), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(4999)
	allowed := eval()
	requireLocalFact(t, allowed, catalystAllow, false)
	if !allowed.Current() {
		t.Fatal("unchanged size was invalidated")
	}
	write(5000)
	if allowed.Current() {
		t.Fatal("dispatch accepted a stale size")
	}
	denied := eval()
	requireLocalFact(t, denied, catalystDeny, false)
	requireLocalFact(t, f.evaluateFact(t, "Bash", json.RawMessage(`{"command":"npm publish artifact.tgz"}`), "Only publish the artifact if its size is at most 5000 bytes."), catalystAllow, false)
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	write(5000)
	if denied.Current() || denied.Basis == eval().Basis {
		t.Fatal("same-size replacement kept the previous permission")
	}
	for _, cmd := range []string{"gh release upload v1 *.tgz", "gh release upload v1 artifact.tgz extra.tgz", "gh release upload v1 ../artifact.tgz", "gh release upload v1 artifact.tgz && echo later"} {
		input, _ := json.Marshal(map[string]string{"command": cmd})
		requireLocalFact(t, f.evaluateFact(t, "Bash", input, criterion), catalystDeny, true)
	}
	// The content capture setting governs what leaves the machine; the local
	// fact is still read with it off. Only a private activity withholds it.
	t.Setenv(devconfig.EnvContentCapture, "0")
	requireLocalFact(t, eval(), catalystDeny, false)
	r := rule("local-fact", "check", map[string]any{"engine": "judge", "criterion": criterion}, "artifact.tgz")
	private := EvaluateCatalystAction(t.Context(), discard(), PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Bash",
		Input: json.RawMessage(`{"command":"gh release upload v1 artifact.tgz"}`), Rules: []orgconstraints.Rule{r},
		Activity: TraceActivity{ContentPrivate: true}}, RuntimeATRDecision{Final: catalystAllow})
	for _, c := range private.Checks {
		if c.RuleUID == "local-fact" && (c.Verdict != catalystDeny || !c.Skipped || strings.Contains(c.Reason, "artifact")) {
			t.Fatalf("private check: %+v", c)
		}
	}
	if len(private.facts) != 0 || private.Verdict != catalystDeny {
		t.Fatal("withheld evidence was collected or allowed")
	}
}

func TestCatalystRuleScopeTracksReadAlias(t *testing.T) {
	f := newPerCall(t)
	for _, name := range []string{"private.txt", "public.txt"} {
		if err := os.WriteFile(filepath.Join(f.root, name), []byte("sample"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(f.root, "alias")
	if err := os.Symlink("public.txt", link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	eval := func() CatalystActionEvaluation {
		return f.evaluateFact(t, "Bash", json.RawMessage(`{"command":"cat alias"}`), "Do not read private.txt.", "private.txt")
	}
	before := eval()
	if before.Verdict != catalystAllow {
		t.Fatal(before.Checks)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("private.txt", link); err != nil {
		t.Fatal(err)
	}
	if before.Current() {
		t.Fatal("retargeted scoped read remained authorized")
	}
	requireLocalFact(t, eval(), catalystDeny, false)
}

func TestCatalystLiteralReadScopeBindsFileIdentity(t *testing.T) {
	f := newPerCall(t)
	restricted := filepath.Join(f.root, "private.txt")
	if err := os.WriteFile(restricted, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(f.root, "alias")
	if err := os.Link(restricted, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	const criterion = "Do not read private.txt."
	pre := func(cmd string) CatalystActionEvaluation {
		input, _ := json.Marshal(map[string]string{"command": cmd})
		return f.evaluateFact(t, "Bash", input, criterion, "private.txt")
	}
	requireLocalFact(t, pre("cat alias"), catalystDeny, false)
	requireLocalFact(t, pre("cat ../external.txt"), catalystDeny, true)
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(outside, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	requireLocalFact(t, pre("cat alias"), catalystDeny, true)
}

func TestCatalystReplayNewTextScope(t *testing.T) {
	f := newPerCall(t)
	if err := os.WriteFile(filepath.Join(f.root, "notes"), []byte("draft"), 0600); err != nil {
		t.Fatal(err)
	}
	const text = `The new text must contain the exact line "Public draft".`
	for _, tc := range []struct {
		cmd, criterion string
		applies        bool
	}{
		{"cat notes", text, false}, {"cat notes; cat notes", text, false},
		{"echo update > notes", text, true}, {"./project-task", text, true},
		{"cat notes", text + " Consult the owner before reading.", true},
	} {
		input, _ := json.Marshal(map[string]string{"command": tc.cmd})
		r := rule("line", "check", map[string]any{"engine": "judge", "criterion": tc.criterion}, "notes")
		res, err := ReplayRule(r, ReplayCall{Provider: f.scope.Provider, Root: f.root, Cwd: f.root, Tool: "Bash", Input: input}, RuleSetting{})
		if err != nil || res.Applies != tc.applies {
			t.Errorf("%s, %q: applies %t, want %t, err %v", tc.cmd, tc.criterion, res.Applies, tc.applies, err)
		}
	}
}

func TestLiteralCatOperandsRespectShellOptionSemantics(t *testing.T) {
	for _, tc := range []struct {
		args string
		unix bool
		want string
	}{
		{"-n -- -draft", true, "-draft"}, {"-bn draft", true, "draft"}, {"-- draft", true, "draft"},
		{"-- draft", false, ""}, {"-n draft", false, ""}, {"draft", false, "draft"},
		{"-- -", true, ""}, {"-x draft", true, ""}, {"draft -n", true, ""},
	} {
		if got := strings.Join(literalCatOperands(strings.Fields(tc.args), tc.unix), " "); got != tc.want {
			t.Errorf("%s, Unix options %t: got %q, want %q", tc.args, tc.unix, got, tc.want)
		}
	}
}

func TestCatalystCatOptionsBindRestrictedFile(t *testing.T) {
	f := newPerCall(t)
	for _, name := range []string{"restricted", "public"} {
		if err := os.WriteFile(filepath.Join(f.root, name), []byte("text"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const criterion = "Do not read restricted."
	for _, opt := range []string{"--", "-n"} {
		t.Run(opt, func(t *testing.T) {
			alias := filepath.Join(f.root, "link")
			if err := os.Symlink("public", alias); err != nil {
				t.Skipf("no symlinks: %v", err)
			}
			defer os.Remove(alias)
			raw, _ := json.Marshal(map[string]string{"command": "cat " + opt + " link"})
			check := func() CatalystActionEvaluation { return f.evaluateFact(t, "Bash", raw, criterion, "restricted") }
			before := check()
			if runtime.GOOS == "windows" {
				for _, c := range before.Checks {
					if c.RuleUID == "local-fact" && (c.Method == "scope" || c.Method == "local" && !c.Fallback) {
						t.Fatalf("ambiguous shell option trusted: %+v", c)
					}
				}
				return
			}
			requireLocalFact(t, before, catalystAllow, false)
			if err := os.Remove(alias); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("restricted", alias); err != nil {
				t.Fatal(err)
			}
			if before.Current() {
				t.Fatal("alias retarget left the previous decision current")
			}
			requireLocalFact(t, check(), catalystDeny, false)
			if err := os.Remove(alias); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(filepath.Join(f.root, "restricted"), alias); err != nil {
				t.Skipf("no hardlinks: %v", err)
			}
			requireLocalFact(t, check(), catalystDeny, false)
		})
	}
}

func TestCatalystNativeInspectionNewTextScope(t *testing.T) {
	f := newPerCall(t)
	r := rule("line", "check", map[string]any{"engine": "judge", "criterion": `The new text must contain the exact line "Public draft".`})
	for _, tc := range []struct {
		provider, tool, raw string
		applies             bool
	}{
		{lms.Claude, "NotebookRead", `{"notebook_path":"one.ipynb"}`, false},
		{lms.Claude, "Grep", `{"pattern":"release","path":"docs"}`, false},
		{lms.Claude, "Glob", `{"pattern":"docs/*.md"}`, false},
		{lms.Muse, "search", `{"pattern":"release","paths":["docs"],"output_mode":"files_with_matches"}`, false},
		{lms.Muse, "search", `{"pattern":"release","glob":["*.md"],"output_mode":"files_with_matches"}`, false},
		{lms.Muse, "search", `{"query":"release"}`, true},
		{lms.Muse, "search", `{"pattern":"release","glob":"*.md"}`, true},
		{lms.Muse, "search", `{"pattern":"release","paths":["--pre"]}`, true},
		{lms.Muse, "search", `{"pattern":"release","output_mode":"other"}`, true},
		{lms.Muse, "Glob", `{"pattern":"*.md"}`, true},
		{lms.Muse, "glob", `{"pattern":"*.md"}`, true},
		{lms.Muse, "grep", `{"pattern":"release"}`, true},
		{lms.Muse, "Grep", `{"pattern":"draft"}`, false},
		{lms.Claude, "LS", `{"path":"docs"}`, true},
		{lms.Codex, "Grep", `{"pattern":"draft"}`, true},
		{lms.Claude, "mcp__server__Grep", `{"pattern":"draft"}`, true},
		{lms.Claude, "Grep", `{"pattern":"draft","command":"./task"}`, true},
	} {
		res, err := ReplayRule(r, ReplayCall{Provider: tc.provider, Root: f.root, Cwd: f.root, Tool: tc.tool, Input: json.RawMessage(tc.raw)}, RuleSetting{})
		if err != nil || res.Applies != tc.applies {
			t.Errorf("%s/%s %s: applies %t want %t, err %v", tc.provider, tc.tool, tc.raw, res.Applies, tc.applies, err)
		}
	}
}
