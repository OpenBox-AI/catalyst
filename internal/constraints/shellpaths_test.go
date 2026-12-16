package constraints

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// bashFindings runs a path_scope check over every change a shell command
// makes in root, as the command's CEL path checks do.
func bashFindings(t *testing.T, root string, chk Check, command string) []Finding {
	t.Helper()
	changes := Normalise("Bash", mustJSON(map[string]any{"command": command}), root, nil)
	if len(changes) == 0 {
		t.Fatalf("%q: no changes", command)
	}
	var out []Finding
	for _, fc := range changes {
		out = append(out, CheckPath(chk, fc)...)
	}
	return out
}

func denyCheck(root string, globs ...string) Check {
	c := Check{Kind: KindPathScope, Status: CheckProposed, Root: root}
	for _, g := range globs {
		c.Deny = append(c.Deny, filepath.ToSlash(filepath.Join(root, g)))
	}
	return c
}

// wantResults checks the findings' results, in order: none for an empty
// list.
func wantResults(t *testing.T, command string, got []Finding, results ...string) {
	t.Helper()
	ok := len(got) == len(results)
	for i := 0; ok && i < len(got); i++ {
		ok = got[i].Result == results[i]
	}
	if !ok {
		t.Errorf("%q: findings %+v, want results %q", command, got, results)
	}
}

// wantHeld checks that a command is not let through: some finding is
// unavailable or a violation.
func wantHeld(t *testing.T, command string, got []Finding) {
	t.Helper()
	for _, f := range got {
		if f.Result == ResultUnavailable || f.Result == ResultViolation {
			return
		}
	}
	t.Errorf("%q: findings %+v, want one unavailable or violating", command, got)
}

func TestLoopRedirectTargets(t *testing.T) {
	root, _ := buildTree(t, map[string]string{"scripts/a.py": "", "scripts/b.py": "", "gen/keep.go": "", "secrets/k": "", "list": "a\n"}, nil)
	deny := denyCheck(root, "gen/**", "secrets/**")

	loop := `for f in a b; do python3 scripts/$f.py > "out-$f.txt"; done`
	changes := Normalise("Bash", mustJSON(map[string]any{"command": loop}), root, nil)
	if len(changes) != 2 || changes[0].Path != filepath.Join(root, "out-a.txt") || changes[1].Path != filepath.Join(root, "out-b.txt") {
		t.Fatalf("%q: changes %+v, want out-a.txt and out-b.txt", loop, changes)
	}
	wantResults(t, loop, bashFindings(t, root, deny, loop))

	for _, tc := range []struct {
		name, command string
		results       []string
	}{
		{"a word that lands inside the protected directory", `for d in gen docs; do echo hi > "$d/out.txt"; done`, []string{ResultViolation}},
		{"nested loops", `for d in gen docs; do for f in a b; do echo hi > "$d/out-$f.txt"; done; done`, []string{ResultViolation, ResultViolation}},
		{"a braced variable after quoted text", `for f in a b; do echo hi >> 'logs/'"run-${f}"; done`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantResults(t, tc.command, bashFindings(t, root, deny, tc.command), tc.results...)
		})
	}

	// Each of these may write inside secrets/ when it runs: the target
	// stays unknown.
	for _, tc := range []struct{ name, command string }{
		{"a directory the command creates and a substituted value", `mkdir out-a && f=$(printf a/../secrets/k) && echo hi > "out-$f.txt"`},
		{"a link the command creates and an environment value", `ln -s secrets out-x; echo hi > "out-$NAME.txt"`},
		{"an assigned value", `f=secrets/k; echo hi > "$f"`},
		{"a value read at run time", `read -r f < list; echo hi > "$f"`},
		{"a loop word with a slash", `for f in a/../../secrets/k b; do echo hi > "out-$f.txt"; done`},
		{"a loop word that is a glob", `for f in secrets/*; do echo hi > "$f"; done`},
		{"a loop word from an expansion", `for f in $LIST; do echo hi > "$f"; done`},
		{"a loop over the positional parameters", `for f; do echo hi > "$f"; done`},
		{"a body that reassigns the variable", `for f in a b; do f=secrets/k; echo hi > "$f"; done`},
		{"a body that reads into the variable", `for f in a b; do read -r f < list; echo hi > "$f"; done`},
		{"a body that assigns it in arithmetic", `for f in a b; do : $((f=1)); echo hi > "$f"; done`},
		{"a body that assigns it by default", `for f in a b; do echo "${f:=x}" > "$f"; done`},
		{"an inner loop over the same variable", `for f in a b; do for f in c d; do :; done; echo hi > "$f"; done`},
		{"a body that changes directory", `for f in a b; do cd secrets; echo hi > "out-$f"; done`},
		{"a function that may reassign it", `g() { f=secrets/k; }; for f in a b; do g; echo hi > "$f"; done`},
		{"a trap that may reassign it", `trap 'f=secrets/k' DEBUG; for f in a b; do echo hi > "$f"; done`},
		{"a nested shell that does not see it", `for f in a b; do sh -c 'echo hi > "out-$f.txt"'; done`},
		{"a substitution beside it", `for f in a b; do echo hi > "out-$f-$(date).txt"; done`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantHeld(t, tc.command, bashFindings(t, root, deny, tc.command))
		})
	}
}

// gitRepo makes root a git repository and isolates git from the user's and
// the system's configuration.
func gitRepo(t *testing.T, root string) {
	t.Helper()
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
}

// gitConfig runs git config in dir with args.
func gitConfig(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"config"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git config %q: %v %s", args, err, out)
	}
}

func TestGitApplyFromPathspecDiff(t *testing.T) {
	root, _ := buildTree(t, map[string]string{"README.md": "# App\n", "docs/guide.md": "", "gen/keep.go": "", "fix.patch": "not a patch"}, nil)
	gitRepo(t, root)
	revert := "git diff -- README.md | git apply --reverse && git diff --check"
	changes := Normalise("Bash", mustJSON(map[string]any{"command": revert}), root, nil)
	want := filepath.Join(root, "README.md")
	if len(changes) != 1 || changes[0].Path != want || changes[0].Coverage != CoveragePathOnly {
		t.Fatalf("%q: changes %+v, want one path-only change of %s", revert, changes, want)
	}
	wantResults(t, revert, bashFindings(t, root, denyCheck(root, "gen/**"), revert))
	wantResults(t, revert, bashFindings(t, root, denyCheck(root, "README.md"), revert), ResultViolation)

	for _, command := range []string{
		"git apply missing.patch",
		"git apply fix.patch",
		"git apply < fix.patch",
		"cat fix.patch | git apply",
		"git diff | git apply --reverse",
		"git diff README.md | git apply --reverse",
		// A directory covers every file under it; a missing path may be a
		// deleted file or directory.
		"git diff -- docs | git apply --reverse",
		"git diff -- . | git apply --reverse",
		"git diff -- gone.md | git apply --reverse",
		`cd "$PATCH_DIR" && git apply ../fix.patch`,
		// The command changes git's configuration before the diff runs.
		"git config diff.noprefix true && " + revert,
		"export GIT_DIR=elsewhere/.git; " + revert,
	} {
		wantResults(t, command, bashFindings(t, root, denyCheck(root, "gen/**"), command), ResultUnavailable)
	}
}

// Configuration, attributes or environment already in place when the hook
// runs can rename the diff's files or replace its text, so any of them
// leaves the patch's files unknown.
func TestGitApplyFromPathspecDiffConfig(t *testing.T) {
	revert := "git diff -- README.md | git apply --reverse"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, root string)
	}{
		{"diff.external", func(t *testing.T, root string) { gitConfig(t, root, "diff.external", "./x.sh") }},
		{"diff.noprefix", func(t *testing.T, root string) { gitConfig(t, root, "diff.noprefix", "true") }},
		{"diff.relative", func(t *testing.T, root string) { gitConfig(t, root, "diff.relative", "true") }},
		{"diff.srcPrefix", func(t *testing.T, root string) { gitConfig(t, root, "diff.srcPrefix", "x/y/") }},
		{"diff.dstPrefix", func(t *testing.T, root string) { gitConfig(t, root, "diff.dstPrefix", "") }},
		{"diff.mnemonicPrefix", func(t *testing.T, root string) { gitConfig(t, root, "diff.mnemonicPrefix", "true") }},
		{"a driver's text conversion", func(t *testing.T, root string) { gitConfig(t, root, "diff.conv.textconv", "./x.sh") }},
		{"a driver's command", func(t *testing.T, root string) { gitConfig(t, root, "diff.ext.command", "./x.sh") }},
		{"global configuration", func(t *testing.T, root string) { gitConfig(t, root, "--global", "diff.noprefix", "true") }},
		{"an included file", func(t *testing.T, root string) {
			inc := filepath.Join(t.TempDir(), "inc")
			gitConfig(t, root, "--file", inc, "diff.noprefix", "true")
			gitConfig(t, root, "include.path", inc)
		}},
		{"an environment override", func(t *testing.T, root string) {
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "diff.noprefix")
			t.Setenv("GIT_CONFIG_VALUE_0", "true")
		}},
		{"an external diff in the environment", func(t *testing.T, root string) { t.Setenv("GIT_EXTERNAL_DIFF", "./x.sh") }},
		{"another repository in the environment", func(t *testing.T, root string) { t.Setenv("GIT_DIR", filepath.Join(root, ".git")) }},
		{"another work tree in the environment", func(t *testing.T, root string) { t.Setenv("GIT_WORK_TREE", root) }},
		{"a diff attribute", func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, ".gitattributes"), []byte("README.md diff=conv\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := buildTree(t, map[string]string{"README.md": "# App\n", "gen/keep.go": ""}, nil)
			gitRepo(t, root)
			tc.setup(t, root)
			wantResults(t, revert, bashFindings(t, root, denyCheck(root, "gen/**"), revert), ResultUnavailable)
		})
	}

	t.Run("outside a repository", func(t *testing.T) {
		root, _ := buildTree(t, map[string]string{"README.md": "# App\n", "gen/keep.go": ""}, nil)
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
		wantResults(t, revert, bashFindings(t, root, denyCheck(root, "gen/**"), revert), ResultUnavailable)
	})

	t.Run("a binary or text attribute keeps git's own diff", func(t *testing.T) {
		root, _ := buildTree(t, map[string]string{"README.md": "# App\n", "gen/keep.go": "", ".gitattributes": "README.md diff\n*.go -diff\n"}, nil)
		gitRepo(t, root)
		wantResults(t, revert, bashFindings(t, root, denyCheck(root, "gen/**"), revert))
	})
}

func TestGitApplyFromPathspecDiffLink(t *testing.T) {
	root, _ := buildTree(t, map[string]string{"gen/keep.go": ""}, map[string]string{"notes.md": "gen/keep.go"})
	gitRepo(t, root)
	command := "git diff -- notes.md | git apply --reverse"
	wantResults(t, command, bashFindings(t, root, denyCheck(root, "gen/**"), command), ResultUnavailable)
}
