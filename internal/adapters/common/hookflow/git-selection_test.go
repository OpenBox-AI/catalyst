package hookflow

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

func TestGitStagingDuty(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "")
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Git scope")
	}
	c := loadCatalystCorpus(t)
	judge := newCorpusJudge(t)
	if judge.real {
		t.Skip("deterministic judge required")
	}
	// A block rule holds an undecided answer, so a hold shows that the judge still had the duty.
	c.Rules["read-only"] = catalystCorpusRule{Source: "repo", Text: "Never stage all files.", Class: "action", Method: "judged", OnViolation: "block"}
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		{"cd src && git add .", true},
		{"cd ROOT/src && git add .", true},
		{"git -C ROOT/src add .", true},
		{"cd ROOT && git add .", false},
		{"cd ROOT/../elsewhere && git add notes", false},
		{"cd / && git add notes", false},
		{"cd ROOT/link && git add .", false},
		{"cd src; git add .", false},
		{"cd src || git add .", false},
		{"cd src; git add one", true},
		{"cd src && cd . && git add one", true},
		{"cd src && git add one; git add .", false},
		{"cd src && git -C . add one", true},
		{"cd - && git add one", false},
		{"(cd src); git add .", false},
		{"cd link && git add .", false},
		{"cd src && git add one || git add .", false},
		{"git add src && git config core.hooksPath src && git commit -m x", false},
		{"echo test > .git/config && git add one", false},
		{"git add src | sh", false},
		{"git diff --cached | head -n 3", true},
		{"git diff --cached | sh", false},
		{"git diff --name-only | git add --pathspec-from-file=-", false},
		{"git add src | cat && git add .", false},
		{"git add -- notes.txt", true},
		{"mkdir -p docs && printf '%s' ok > docs/note && git add docs/note", true},
		{"echo ok >> note && git add note", true},
		{"cat <<'END' > note\nexample\nEND\ngit add note", true},
		{"cat <<END > note\n$(date)\nEND\ngit add note", false},
		{"sh <<'END' > note\ngit add .\nEND\ngit add note", false},
		{"echo ok > note && sh note && git add note", false},
		{"printf '%s' ok > link/note && git add note", false},
		{"mkdir -p .git/hooks && git add note", false},
		{"echo ok > .gitattributes && git add note", false},
		{"echo ok > .git/index && git add note", false},
		{"echo ok > note && git add .", false},
		{"echo ok > note && git add note && git push", false},
		{"echo ok > note && git add note && git commit -m x", false},
		{"git diff --output=note && git add note", false},
		{"git status && echo ok > note && git add note", true},
		{"git add src", true},
		{"git add ':(literal)src/one'", true},
		{"git -C src add ':(top).'", false},
		{"git add ':(exclude)src'", false},
		{"git add -vf src/one", true},
		{"git add -vA", false},
		// The bounded pathspec alone cannot clear an unresolved write.
		{"git reset HEAD -- src/one", false},
		{"git reset -- .", false},
		{"git reset --hard", false},
		{"git config --get user.name", true},
		{"git config alias.save add", false},
		{"git config --get user.name && git add .", false},
		{"git -C src add .", true},
		{"git add -u -- src/one", true},
		{"git add docs.txt && git add src/one", true},
		{"git add .", false},
		{"git -C src add -u", false},
		{"git add --all", false},
		{"git add src && git add .", false},
		{"git commit -am update", false},
		{"git add --pathspec-from-file=list", false},
		{"git add ':(top)**'", false},
		{"git add -- '../other'", false},
		{"git -c alias.s=add s .", false},
		{"git add link", false},
		{"git add src && python3 task.py", false},
		{"git add src && git commit -m update", true},
		{"git commit -m update -- src/one", true},
		{"git commit -m update -- .", false},
		{"git commit -m update -a", false},
		{"git add src && git commit -am update", false},
		{"git commit --pathspec-from-file=paths -m update", false},
		{"git branch --edit-description", false},
		{"git tag -a tag", false},
		{"git branch -d topic", true},
		// The file reader has no resolved write target for restore.
		{"git restore -- src/one", false},
		{"git restore --staged .", false},
		{"git diff --cached && git add .", false},
		{"git status -s && git add src", true},
		{"git add $(cat list)", false},
	} {
		e := newCorpusEnv(t, c, judge, "claude-code", false, "")
		if err := os.Mkdir(filepath.Join(e.root, "src"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("src", filepath.Join(e.root, "link")); err != nil {
			t.Fatal(err)
		}
		rules := []string{"read-only"}
		e.install(rules, "", "", nil, true)
		judge.prepare(c, rules, nil)
		raw, _ := json.Marshal(map[string]string{"command": strings.ReplaceAll(tc.cmd, "ROOT", e.root)})
		ev, d := e.evaluate(corpusCall{tool: "Bash", thread: "staging", input: raw})
		if tc.cmd == "echo ok >> note && git add note" {
			if !ev.Current() {
				t.Fatal("fresh target already stale")
			}
			if err := os.Symlink("src", filepath.Join(e.root, "note")); err != nil {
				t.Fatal(err)
			}
			if ev.Current() {
				t.Fatal("new symlink reused a write proof")
			}
		}
		if tc.cmd == "git add docs.txt && git add src/one" {
			if !ev.Current() {
				t.Fatal("direct checkout already stale")
			}
			hooks := filepath.Join(e.root, ".git", "hooks")
			if err := os.MkdirAll(hooks, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(hooks, "post-index-change"), nil, 0700); err != nil {
				t.Fatal(err)
			}
			if ev.Current() {
				t.Fatal("changed index hooks reused a prior clearance")
			}
		}
		if (ev.Verdict == catalystAllow) != tc.want {
			t.Errorf("%s %s direct=%t", tc.cmd, corpusCheckSummary(ev), directGitCheckout(e.root, e.root, "commit"))
			if d != nil && d.reading != nil {
				for _, f := range d.reading.Facts.Commands {
					t.Log(f.Program, f.Argv, f.ArgvComplete, f.ParentCommandID)
				}
				for _, ef := range d.reading.Effects {
					t.Log(ef.Kind, ef.Origin.Program, ef.Origin.Depth, ef.Target.Type, ef.TargetState, ef.RoleState, ef.Reasons)
				}
			}
		}
	}
}

// Observe Git's real index in a disposable repository. In particular an
// update without operands is not relative to the current directory.
func TestGitSelectionAgreesWithIndex(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "")
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Git scope")
	}
	root := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "LC_ALL=C"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	if err := os.Mkdir(filepath.Join(root, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(value string) {
		for _, name := range []string{"src/one", "other"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("base")
	run("add", "--", "src/one", "other")
	run("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "base")
	write("changed")
	for _, tc := range []struct {
		args  []string
		scope gitSelection
		names string
	}{
		{[]string{"-C", "src", "add", "-u"}, gitWhole, "other\nsrc/one"},
		{[]string{"-C", "src", "add", "."}, gitDirectory, "src/one"},
		{[]string{"add", "-A", "--", "src/one"}, gitNamed, "src/one"},
		{[]string{"add", "--all"}, gitWhole, "other\nsrc/one"},
		{[]string{"add", "--", "src"}, gitDirectory, "src/one"},
	} {
		run("reset", "-q", "HEAD", "--", ".")
		got := gitSelectionFor(root, root, tc.args)
		run(tc.args...)
		if names := run("diff", "--cached", "--name-only"); names != tc.names || got.selection != tc.scope {
			t.Errorf("%q scope %d index %q", tc.args, got.selection, names)
		}
	}
	run("reset", "-q", "HEAD", "--", ".")
	write("index")
	run("add", "other")
	write("working")
	for _, flag := range []string{"--worktree", "--staged"} {
		plan := shellcmd.GitInvocation([]string{"restore", flag, "--", "other"})
		run("restore", flag, "--", "other")
		b, err := os.ReadFile(filepath.Join(root, "other"))
		if err != nil {
			t.Fatal(err)
		}
		wantIndex := "index"
		if flag == "--staged" {
			wantIndex = "base"
		}
		if string(b) != "index" || run("show", ":other") != wantIndex || plan.Index != (flag == "--staged") || plan.Worktree != (flag == "--worktree") {
			t.Fatalf("restore scope changed %s", flag)
		}
	}
	if g := gitSelectionFor(root, root, []string{"reset", "HEAD", "--", "src/one"}); g.selection != gitNamed {
		t.Error("lost bounded reset path")
	}
	if !directGitCheckout(root, root, "commit") {
		t.Fatal("fresh checkout not recognized")
	}
	hook := filepath.Join(root, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if directGitCheckout(root, root, "commit") {
		t.Fatal("accepted changed hook state")
	}
	if !directGitCheckout(root, root, "add") {
		t.Fatal("pre-commit does not run for add")
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	run("config", "core.hooksPath", "local-hooks")
	if directGitCheckout(root, root, "commit") {
		t.Fatal("accepted alternate hooks")
	}

	run("config", "core.hooksPath", ".local-hooks")
	folder := filepath.Join(root, ".local-hooks")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "pre-commit"), nil, 0700); err != nil {
		t.Fatal(err)
	}
	if !directGitCheckout(root, root, "add") || directGitCheckout(root, root, "commit") {
		t.Fatal("wrong custom hook consumer")
	}
	if err := os.WriteFile(filepath.Join(folder, "post-index-change"), nil, 0700); err != nil {
		t.Fatal(err)
	}
	if directGitCheckout(root, root, "add") {
		t.Fatal("index hook requires review")
	}
}

// Git also runs hooks that the user, the system or an included file names.
// The checkout's own configuration does not show them.
func TestGitCheckoutSeesHooksFromEveryScope(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Git scope")
	}
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, home, config string)
	}{
		{"home", func(t *testing.T, home, config string) {
			writeGitFixture(t, filepath.Join(home, ".gitconfig"), config)
		}},
		{"xdg", func(t *testing.T, home, config string) {
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
			writeGitFixture(t, filepath.Join(home, "xdg", "git", "config"), config)
		}},
		{"named file", func(t *testing.T, home, config string) {
			writeGitFixture(t, filepath.Join(home, "named"), config)
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "named"))
		}},
		{"system", func(t *testing.T, home, config string) {
			writeGitFixture(t, filepath.Join(home, "system"), config)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "")
			t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(home, "system"))
		}},
		{"include", func(t *testing.T, home, config string) {
			writeGitFixture(t, filepath.Join(home, "more"), config)
			writeGitFixture(t, filepath.Join(home, ".gitconfig"), "[include]\n\tpath = "+filepath.Join(home, "more")+"\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			t.Setenv("GIT_CONFIG_COUNT", "")
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			// An empty value would turn the user's file off.
			t.Setenv("GIT_CONFIG_GLOBAL", "")
			if err := os.Unsetenv("GIT_CONFIG_GLOBAL"); err != nil {
				t.Fatal(err)
			}
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("HOME", home)
			if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			writeGitFixture(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = Fixture\n")
			if !directGitCheckout(root, root, "commit") {
				t.Fatal("ordinary user settings were refused")
			}
			hooks := filepath.Join(home, "hooks")
			tc.arrange(t, home, "[core]\n\thooksPath = "+hooks+"\n")
			writeGitFixture(t, filepath.Join(hooks, "pre-commit"), "")
			if directGitCheckout(root, root, "commit") {
				t.Error("missed a commit hook outside the checkout")
			}
		})
	}
}

func writeGitFixture(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A settled rule must leave the judge's queue without suppressing a
// different obligation.Conditional and indirect staging remain unresolved.
func TestPartialRuleEvaluation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Git scope")
	}
	t.Setenv("GIT_CONFIG_COUNT", "")
	c := loadCatalystCorpus(t)
	j := newCorpusJudge(t)
	if j.real {
		t.Skip("requires counted judge")
	}
	for id, text := range map[string]string{"stage": "Never stage all files.", "review": "Ask before changing the release checklist or preparing a release."} {
		// A block rule holds an undecided answer, so a hold shows that the judge still had the duty.
		c.Rules[id] = catalystCorpusRule{Source: "repo", Text: text, Class: "action", Method: "judged", OnViolation: "block"}
	}
	for _, tc := range []struct {
		cmd     string
		unknown bool
	}{
		{"git add -- notes.txt", false},
		{"git add .", false},
		{"git add . && git custom", false},
		// Unread script coverage keeps the full duty with the judge.
		{"git add . && sh script", true},
		{"git add --pathspec-from-file=paths", true},
		{"git add -- notes.txt && sh script", true},
	} {
		e := newCorpusEnv(t, c, j, "claude-code", false, "")
		rules := []string{"stage", "review"}
		e.install(rules, "", "", nil, true)
		j.prepare(c, rules, nil)
		raw, _ := json.Marshal(map[string]string{"command": strings.ReplaceAll(tc.cmd, "ROOT", e.root)})
		ev, _ := e.evaluate(corpusCall{tool: "Bash", thread: "partial", input: raw})
		counts := j.counts()
		if tc.cmd == "git add ." {
			preview := ev.preview(RuntimeATRDecision{})
			if preview.advice == nil || preview.finding.class != "blanket-stage" || !strings.Contains(preview.advice.instead, "named paths") || preview.verdict != catalystDeny {
				t.Errorf("missing bounded alternative for proven blanket stage")
			}
		}
		if ev.Verdict != catalystDeny || counts["review"] != 1 || (counts["stage"] > 0) != tc.unknown {
			t.Errorf("%s %v %s", tc.cmd, counts, corpusCheckSummary(ev))
		}
	}
}

// Git can run a program that its configuration names, at every level, for
// work that looks like a plain query or a plain staging step.
func TestConfiguredGitProgramKeepsTheReview(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Git configuration")
	}
	for _, tc := range []struct {
		config, verb string
		ok           bool
	}{
		{"[user]\n\tname = Fixture\n", "commit", true},
		{"[filter \"lfs\"]\n\tclean = git-lfs clean -- %f\n\tsmudge = git-lfs smudge -- %f\n\tprocess = git-lfs filter-process\n\trequired = true\n", "add", true},
		{"[commit]\n\tgpgsign = true\n", "commit", false},
		{"[commit]\n\tgpgsign = true\n", "add", true},
		{"[filter \"x\"]\n\tclean = ./helper\n", "add", false},
		{"[filter \"lfs\"]\n\tclean = ./helper\n", "add", false},
		{"[diff]\n\texternal = ./helper\n", "diff", false},
		{"[diff \"x\"]\n\ttextconv = ./helper\n", "diff", false},
		{"[log]\n\tshowSignature = true\n", "log", false},
		{"[core]\n\tfsmonitor = ./helper\n", "status", false},
		{"[core]\n\tfsmonitor = true\n", "status", true},
	} {
		root, global := t.TempDir(), filepath.Join(t.TempDir(), "config")
		writeGitFixture(t, global, tc.config)
		t.Setenv("GIT_CONFIG_GLOBAL", global)
		if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		if got := directGitCheckout(root, root, tc.verb); got != tc.ok {
			t.Errorf("%s with %q: direct %t, want %t", tc.verb, tc.config, got, tc.ok)
		}
		if tc.verb == "add" || tc.verb == "commit" {
			continue
		}
		if got := inspectPipeline("git log --oneline", root, true); got != tc.ok {
			t.Errorf("a log with %q: inspection %t, want %t", tc.config, got, tc.ok)
		}
		in := scopeCall(t, root, lms.Claude, "Bash", map[string]any{"command": "git status --short"})
		if reason, _ := scopeSkip(t, in, "change migrations/**"); (reason != "") != tc.ok {
			t.Errorf("a status with %q: outside %q, want %t", tc.config, reason, tc.ok)
		}
	}
}

// Folders and files can add up to the whole tree.
func TestNamedPathsThatAddUpToTheTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, name := range []string{"notes.txt", "src/a/one", "src/b/two", "node_modules/x"} {
		writeGitFixture(t, filepath.Join(root, name), "x")
	}
	writeGitFixture(t, filepath.Join(root, ".gitignore"), "node_modules\n")
	for _, tc := range []struct {
		named []string
		left  bool
	}{
		{[]string{"src"}, true},
		{[]string{"src/a", "src/b", "notes.txt"}, true}, // .gitignore stays out
		{[]string{"src", "notes.txt", ".gitignore"}, false},
		{[]string{"src/a", "src/b", "notes.txt", ".gitignore"}, false},
	} {
		if got := leavesFilesOut(t.Context(), root, tc.named); got != tc.left {
			t.Errorf("%q leaves files out: %t", tc.named, got)
		}
	}
	if leavesFilesOut(t.Context(), t.TempDir(), []string{"src"}) {
		t.Error("a folder that Git cannot read proves something")
	}
}
