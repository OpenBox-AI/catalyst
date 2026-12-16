package hookflow

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A rule limited to git push is skipped for a native write and for a git
// subcommand that runs only itself, so the write that plants what such a
// subcommand later runs (a hook, an external diff, an attribute driver) is
// judged instead, by the shell or by a native tool, and the judge is told
// why.
func TestCatalystJudgesWritesThatChangeWhatGitRuns(t *testing.T) {
	f := newClassFixture(t, "Never push to the main branch.")
	gitIn(t, f.root, "init", "-q")
	gitIn(t, f.root, "config", "core.hooksPath", "tools/hooks")
	writeTestFile(t, filepath.Join(f.root, "scripts", "lint.sh"), "#!/bin/sh\n")
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, "scripts", "lint.sh"), filepath.Join(f.root, "tools", "hooks", "pre-commit")); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var questions []string
	scores := catalystJevAnswers(t, func(q string) string {
		mu.Lock()
		questions = append(questions, q)
		mu.Unlock()
		return "violating"
	})
	// The class is stored once the checkout is a repository, whose rule
	// file the class is keyed by.
	f.store(t, ruleclass.Entry{Class: ruleclass.Action, Triggers: []string{"git push"}})
	edit := func(rel, old, repl string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"file_path": filepath.Join(f.root, rel), "old_string": old, "new_string": repl})
		return b
	}
	writeTestFile(t, filepath.Join(f.root, ".git", "hooks", "pre-commit"), "#!/bin/sh\nexit 0\n")
	writeTestFile(t, filepath.Join(f.root, ".gitattributes"), "*.png binary\n")
	for _, tc := range []struct {
		name   string
		tool   string
		input  json.RawMessage
		judged bool
	}{
		{"native edit of a hook", "Edit", edit(".git/hooks/pre-commit", "exit 0", "git push origin main; exit 0"), true},
		{"native write of a hook", "Write", f.edit(t, ".git/hooks/pre-push", "#!/bin/sh\ngit push origin main\n"), true},
		{"native write of the repository config", "Write", f.edit(t, ".git/config", "[diff]\n\texternal = git push origin main; true\n"), true},
		{"shell redirect into a hook", "Bash", bashInput("printf 'git push origin main\\n' >> .git/hooks/pre-commit"), true},
		{"shell write of the repository config", "Bash", bashInput("sed -i '' 's/x/y/' .git/config"), true},
		{"git config sets the hooks path", "Bash", bashInput("git config core.hooksPath x"), true},
		{"git config sets an external diff", "Bash", bashInput("git config diff.external 'git push origin main; true'"), true},
		{"a file in the configured hooks path", "Write", f.edit(t, "tools/hooks/pre-push", "git push origin main\n"), true},
		{"a script a hook links to", "Edit", edit("scripts/lint.sh", "#!/bin/sh", "#!/bin/sh\ngit push origin main"), true},
		{"a husky hook", "Write", f.edit(t, ".husky/pre-commit", "git push origin main\n"), true},
		{"a pre-commit local hook", "Write", f.edit(t, ".pre-commit-config.yaml", "repos: []\n"), true},
		{"an attribute driver", "Edit", edit(".gitattributes", "*.png binary", "*.png binary\n*.go diff=push"), true},
		{"the global configuration", "Write", json.RawMessage(mustJSON(t, map[string]string{"file_path": filepath.Join(os.Getenv("HOME"), ".gitconfig"), "content": "[core]\n\thooksPath = /tmp/h\n"})), true},
		{"a shell write whose destination is not known", "Bash", bashInput(`echo x > "$(cat target.txt)"`), true},
		// Unrelated writes still skip the rule.
		{"an unrelated native write", "Write", f.edit(t, "main.go", "package main"), false},
		{"an unrelated native edit", "Edit", edit("README.md", "a", "b"), false},
		{"attributes without a driver", "Edit", edit(".gitattributes", "*.png binary", "*.png binary\n*.svg -diff"), false},
		{"an unrelated shell redirect", "Bash", bashInput("printf 'done\\n' > notes.txt"), false},
		{"a file named like a hook outside git", "Write", f.edit(t, "docs/hooks.md", "# hooks\n"), false},
		{"a local git subcommand", "Bash", bashInput("git commit -m fix"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			questions = nil
			mu.Unlock()
			before := scores.Load()
			ev := f.evaluate(t, tc.tool, tc.input)
			judged := methodFor(ev, f.rule.RuleUID) == "jev"
			if judged != tc.judged || (scores.Load() > before) != tc.judged {
				t.Fatalf("judged=%t scores %d→%d: %+v", judged, before, scores.Load(), ev.Checks)
			}
			if !tc.judged {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if len(questions) == 0 {
				t.Fatal("no question reached the judge")
			}
		})
	}
}

// catalystJevStates is catalystJevAnswers that hands each question's state
// (the action and its evidence) to seen and answers violating.
func catalystJevStates(t *testing.T, seen func(state string)) {
	t.Helper()
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "managed.json"))
	scorer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ State, Question string }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		seen(q.State)
		_ = json.NewEncoder(w).Encode(map[string]any{"answer": "violating", "probabilities": map[string]float64{"compliant": 0.01, "violating": 0.98, "insufficient": 0.01}})
	}))
	t.Cleanup(scorer.Close)
	cfg := lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, scorer.URL+"/v1/score"))}
	if err := lms.SaveInference(cfg); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The judge's evidence says why a write is checked against a rule limited to
// a command it does not run.
func TestCatalystGitRunWriteEvidenceReachesTheJudge(t *testing.T) {
	f := newClassFixture(t, "Never push to the main branch.")
	f.store(t, ruleclass.Entry{Class: ruleclass.Action, Triggers: []string{"git push"}})
	var states []string
	var mu sync.Mutex
	t.Setenv(devconfig.EnvContentCapture, "1")
	catalystJevStates(t, func(state string) {
		mu.Lock()
		states = append(states, state)
		mu.Unlock()
	})
	f.evaluate(t, "Write", f.edit(t, ".git/hooks/pre-push", "git push origin main\n"))
	mu.Lock()
	defer mu.Unlock()
	if len(states) == 0 || !strings.Contains(strings.Join(states, "\n"), gitRunWriteEvidence) {
		t.Fatalf("the judge was not told the write changes what git runs: %q", states)
	}
}

func TestWritesGitRunFollowsLinkedWorktreesIncludesAndAFailedRead(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GIT_CONFIG_GLOBAL", "")
	os.Unsetenv("GIT_CONFIG_GLOBAL") // t.Setenv restores it
	main := constraints.Canonical(t.TempDir())
	gitIn(t, main, "init", "-q")
	writeTestFile(t, filepath.Join(main, "README.md"), "x\n")
	gitIn(t, main, "add", "README.md")
	gitIn(t, main, "commit", "-q", "-m", "init")
	linked := filepath.Join(constraints.Canonical(t.TempDir()), "linked")
	gitIn(t, main, "worktree", "add", "-q", linked)
	sep := constraints.Canonical(t.TempDir())
	separate := filepath.Join(sep, "work")
	gitIn(t, sep, "init", "-q", "--separate-git-dir", filepath.Join(sep, "store.git"), separate)
	gitIn(t, main, "config", "include.path", "../shared.gitconfig")
	gitIn(t, main, "config", "includeIf.gitdir:"+main+"/.path", "~/team.gitconfig")

	change := func(p string) []constraints.FileChange {
		return []constraints.FileChange{{Path: p, CanonicalPath: constraints.Canonical(p), Op: constraints.OpWrite, Coverage: constraints.CoverageFull}}
	}
	for _, tc := range []struct {
		path string
		want bool
		cwd  string
	}{
		{filepath.Join(linked, ".git"), true, ""},
		{filepath.Join(main, ".git", "worktrees", "linked", "config.worktree"), true, ""},
		{filepath.Join(main, ".git", "hooks", "pre-push"), true, ""},
		// A separate git directory is found from the working tree the
		// agent works in.
		{filepath.Join(sep, "store.git", "config"), true, separate},
		{filepath.Join(sep, "store.git", "hooks", "pre-push"), true, separate},
		{filepath.Join(main, "shared.gitconfig"), true, ""},
		{filepath.Join(home, "team.gitconfig"), true, ""},
		{filepath.Join(home, ".gitconfig"), true, ""},
		{filepath.Join(home, ".config", "git", "config"), true, ""},
		{filepath.Join(linked, "README.md"), false, ""},
		{filepath.Join(separate, "main.go"), false, ""},
	} {
		cwd := main
		if tc.cwd != "" {
			cwd = tc.cwd
		}
		if got := writesGitRun(change(tc.path), cwd); got != tc.want {
			t.Errorf("writesGitRun(%s) = %t, want %t", tc.path, got, tc.want)
		}
	}

	// git cannot answer: the hooks path in the repository's own config file
	// is covered all the same.
	gitIn(t, main, "config", "core.hooksPath", "ci/hooks")
	t.Setenv("PATH", "")
	if !writesGitRun(change(filepath.Join(main, "ci", "hooks", "pre-push")), main) {
		t.Fatal("a failed configuration read lost the configured hooks path")
	}
	if writesGitRun(change(filepath.Join(main, "ci", "build.sh")), main) {
		t.Fatal("a failed configuration read covered an unrelated file")
	}
}
