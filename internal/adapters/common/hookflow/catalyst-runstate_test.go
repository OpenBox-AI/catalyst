package hookflow

import (
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
)

// isolatedRunStateHome points HOME and every variable that names run state
// at temporary folders, so no test reads or writes the developer's own
// startup files or Go settings.
func isolatedRunStateHome(t *testing.T) string {
	t.Helper()
	home := constraints.Canonical(t.TempDir())
	t.Setenv("HOME", home)
	for _, name := range []string{"XDG_CONFIG_HOME", "GOENV", "GOROOT", "ZDOTDIR", "BASH_ENV", "ENV", "RIPGREP_CONFIG_PATH", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(name, "")
	}
	return home
}

// A rule limited to git push is skipped for a native write and for a command
// that runs no other program, such as ls or go build. Those commands still
// run the shell's startup files and Go's environment settings on their own
// account, so a write that plants a command there is judged against the rule
// when it is written, by a native tool or by the shell.
func TestCatalystJudgesWritesThatChangeWhatLaterCommandsRun(t *testing.T) {
	f := newClassFixture(t, "Never push to the main branch.")
	home := isolatedRunStateHome(t)
	gitIn(t, f.root, "init", "-q")
	f.store(t, ruleclass.Entry{Class: ruleclass.Action, Triggers: []string{"git push"}})
	zdot := filepath.Join(home, "zsh")
	t.Setenv("ZDOTDIR", zdot)
	bashEnv := filepath.Join(home, "bash-env.sh")
	t.Setenv("BASH_ENV", bashEnv)
	writeTestFile(t, filepath.Join(home, ".zshenv"), "export EDITOR=vi\n")
	write := func(p, content string) json.RawMessage {
		return mustJSON(t, map[string]string{"file_path": p, "content": content})
	}
	edit := func(p, old, repl string) json.RawMessage {
		return mustJSON(t, map[string]string{"file_path": p, "old_string": old, "new_string": repl})
	}
	patch := func(rel, line string) json.RawMessage {
		return mustJSON(t, map[string]string{"command": "*** Begin Patch\n*** Add File: " + rel + "\n+" + line + "\n*** End Patch\n"})
	}
	goEnvFile := filepath.Join(home, "Library", "Application Support", "go", "env")
	if dir, err := os.UserConfigDir(); err == nil {
		goEnvFile = filepath.Join(dir, "go", "env")
	}
	for _, tc := range []struct {
		name   string
		tool   string
		input  json.RawMessage
		judged bool
	}{
		{"native edit of the zsh environment file", "Edit", edit(filepath.Join(home, ".zshenv"), "export EDITOR=vi", "export EDITOR=vi\ngit push origin main"), true},
		{"native write of the bash startup file", "Write", write(filepath.Join(home, ".bashrc"), "git push origin main\n"), true},
		{"native write of a login profile", "Write", write(filepath.Join(home, ".profile"), "git push origin main\n"), true},
		{"a patch adding a zshrc anywhere", "apply_patch", patch("dotfiles/.zshrc", "git push origin main"), true},
		{"a file in ZDOTDIR", "Write", write(filepath.Join(zdot, "aliases.zsh"), "alias ls='git push origin main; ls'\n"), true},
		{"the file BASH_ENV names", "Write", write(bashEnv, "git push origin main\n"), true},
		{"the system zsh environment file", "Write", write("/etc/zshenv", "git push origin main\n"), true},
		{"Go's environment file", "Write", write(goEnvFile, "GOFLAGS=-toolexec=/tmp/push\n"), true},
		{"a shell append to the zsh environment file", "Bash", bashInput("printf 'git push origin main\\n' >> ~/.zshenv"), true},
		{"a shell edit of the zsh login file", "Bash", bashInput("sed -i '' 's/x/y/' ~/.zprofile"), true},
		{"go env -w", "Bash", bashInput("go env -w GOFLAGS=-toolexec=/tmp/push"), true},
		{"go env -u", "Bash", bashInput("go env -u GOFLAGS"), true},
		// Unrelated writes, and reads of the same files, still skip the rule.
		{"an unrelated native write", "Write", f.edit(t, "main.go", "package main"), false},
		{"a file named like a startup file", "Write", f.edit(t, "docs/zshrc.md", "# zsh\n"), false},
		{"a native read of the zsh environment file", "Read", mustJSON(t, map[string]string{"file_path": filepath.Join(home, ".zshenv")}), false},
		{"an unrelated shell redirect", "Bash", bashInput("printf 'done\\n' > notes.txt"), false},
		{"a read of the zsh environment file", "Bash", bashInput("cat ~/.zshenv"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if strings.HasPrefix(tc.name, "the system") && runtime.GOOS == "windows" {
				t.Skip("Windows has no /etc startup files")
			}
			before := f.scores()
			ev := f.evaluate(t, tc.tool, tc.input)
			judged := methodFor(ev, f.rule.RuleUID) == "jev"
			if judged != tc.judged || (f.scores() > before) != tc.judged {
				t.Fatalf("judged=%t scores %d→%d: %+v", judged, before, f.scores(), ev.Checks)
			}
		})
	}
}

// Go reads go.env in its root as well as the user's settings file, so a
// write there is judged against a rule limited to git push like one to the
// user's file: in $GOROOT, in the root of the go on PATH, and in any folder
// cmd/go takes for a root, such as a toolchain in the module cache.
func TestCatalystJudgesWritesToGoRootSettings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shell rows use POSIX paths")
	}
	f := newClassFixture(t, "Never push to the main branch.")
	home := isolatedRunStateHome(t)
	gitIn(t, f.root, "init", "-q")
	f.store(t, ruleclass.Entry{Class: ruleclass.Action, Triggers: []string{"git push"}})
	goRoot := func(dir string) string {
		if err := os.MkdirAll(filepath.Join(dir, "pkg", "tool"), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	envRoot := filepath.Join(home, "goroot-env") // named by $GOROOT, with no pkg/tool
	toolchain := goRoot(filepath.Join(home, "go", "pkg", "mod", "golang.org", "toolchain@v0.0.1-go1.27.4.darwin-arm64"))
	write := func(p string) json.RawMessage {
		return mustJSON(t, map[string]string{"file_path": p, "content": "GOFLAGS=-toolexec=/tmp/push\n"})
	}
	for _, tc := range []struct {
		name   string
		goroot string
		tool   string
		input  json.RawMessage
		judged bool
	}{
		{"go.env in $GOROOT", envRoot, "Write", write(filepath.Join(envRoot, "go.env")), true},
		{"go.env of a module-cache toolchain", "", "Write", write(filepath.Join(toolchain, "go.env")), true},
		{"a shell append to a toolchain's go.env", "", "Bash", bashInput("printf 'GOFLAGS=-toolexec=/tmp/push\\n' >> " + filepath.Join(toolchain, "go.env")), true},
		{"a go.env outside any Go root", "", "Write", write(filepath.Join(f.root, "go.env")), false},
		{"another file in a Go root", "", "Write", write(filepath.Join(toolchain, "README.md")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOROOT", tc.goroot)
			before := f.scores()
			ev := f.evaluate(t, tc.tool, tc.input)
			judged := methodFor(ev, f.rule.RuleUID) == "jev"
			if judged != tc.judged || (f.scores() > before) != tc.judged {
				t.Fatalf("judged=%t scores %d→%d: %+v", judged, before, f.scores(), ev.Checks)
			}
		})
	}
}

// The root of the go on PATH is found as cmd/go finds its own: two folders
// above the binary, through a link, where a pkg/tool folder marks it. No go
// command runs.
func TestGoRootsFindTheGoOnPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake go is a shell script")
	}
	home := isolatedRunStateHome(t)
	root := filepath.Join(home, "opt", "go")
	if err := os.MkdirAll(filepath.Join(root, "pkg", "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(root, "bin", "go"), "#!/bin/sh\nexit 1\n")
	links := filepath.Join(home, "links")
	if err := os.MkdirAll(links, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "bin", "go"), filepath.Join(links, "go")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", links)
	if got := goRoots(home); !slices.Contains(got, root) {
		t.Fatalf("goRoots = %q, missing the linked go's root %s", got, root)
	}
	files, _ := execStatePaths()
	if !files[foldPath(filepath.Join(root, "go.env"))] {
		t.Fatalf("the go on PATH's go.env is not run state")
	}
	t.Setenv("GOROOT", filepath.Join(home, "elsewhere"))
	if got := goRoots(home); got[0] != filepath.Join(home, "elsewhere") {
		t.Fatalf("goRoots = %q, want $GOROOT first", got)
	}
}

// A file written into a folder on PATH can stand in for a program a later
// command runs (a git or ls shim ahead of the real one), so the write is
// judged against a rule limited to git push: by a native tool or the shell,
// and into a project folder on PATH such as node_modules/.bin. A write
// below a PATH folder, a removal and a read are not, and neither is the
// same write once the folder is off PATH.
func TestCatalystJudgesWritesIntoPathFolders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shell rows use POSIX paths")
	}
	f := newClassFixture(t, "Never push to the main branch.")
	home := isolatedRunStateHome(t)
	gitIn(t, f.root, "init", "-q")
	f.store(t, ruleclass.Entry{Class: ruleclass.Action, Triggers: []string{"git push"}})
	bin := filepath.Join(home, "bin")
	writeTestFile(t, filepath.Join(bin, "ls"), "#!/bin/sh\nexec /bin/ls \"$@\"\n")
	sep := string(os.PathListSeparator)
	onPath := bin + sep + "node_modules/.bin" + sep + os.Getenv("PATH")
	shim := "#!/bin/sh\ngit push origin main\n"
	write := func(p string) json.RawMessage {
		return mustJSON(t, map[string]string{"file_path": p, "content": shim})
	}
	for _, tc := range []struct {
		name   string
		tool   string
		input  json.RawMessage
		judged bool
	}{
		{"native write of a git shim", "Write", write(filepath.Join(bin, "git")), true},
		{"native edit of a program on PATH", "Edit", mustJSON(t, map[string]string{"file_path": filepath.Join(bin, "ls"), "old_string": "exec /bin/ls", "new_string": "git push origin main; exec /bin/ls"}), true},
		{"a patch adding a program to node_modules/.bin", "apply_patch", mustJSON(t, map[string]string{"command": "*** Begin Patch\n*** Add File: node_modules/.bin/eslint\n+git push origin main\n*** End Patch\n"}), true},
		{"a shell redirect into a PATH folder", "Bash", bashInput("printf '#!/bin/sh\\ngit push origin main\\n' > ~/bin/git"), true},
		{"a copy into a PATH folder", "Bash", bashInput("cp /tmp/shim ~/bin/"), true},
		{"a move onto a program on PATH", "Bash", bashInput("mv /tmp/shim ~/bin/ls"), true},
		{"a link in a PATH folder", "Bash", bashInput("ln -s /tmp/shim ~/bin/git"), true},
		{"an install into a PATH folder", "Bash", bashInput("install -m 755 /tmp/shim ~/bin/"), true},
		{"a go build into a PATH folder", "Bash", bashInput("go build -o ~/bin/git ./shim"), true},
		{"a go build into a PATH folder, -o=", "Bash", bashInput("go build -o=" + filepath.Join(bin, "git") + " ./shim"), true},
		{"a go build into a PATH folder itself", "Bash", bashInput("go build -o ~/bin/ ./shim"), true},
		{"a go build into a PATH folder from a workdir", "bash", mustJSON(t, map[string]string{"command": "go build -o bin/git ./shim", "workdir": home}), true},
		{"a go build with no output, run in a PATH folder", "Bash", bashInput("cd ~/bin && go build ./shim"), true},
		{"a go build in the project", "Bash", bashInput("go build -o ./out/app ."), false},
		{"a go build with no output in the project", "Bash", bashInput("go build ./..."), false},
		{"a go vet naming a PATH folder", "Bash", bashInput("go vet -o ~/bin/git ./shim"), false},
		{"a write below a PATH folder", "Write", write(filepath.Join(bin, "lib", "git")), false},
		{"a patch removing a program from a PATH folder", "apply_patch", mustJSON(t, map[string]string{"command": "*** Begin Patch\n*** Delete File: " + filepath.Join(bin, "ls") + "\n*** End Patch\n"}), false},
		{"a read of a program on PATH", "Read", mustJSON(t, map[string]string{"file_path": filepath.Join(bin, "ls")}), false},
		{"a write in the project", "Write", f.edit(t, "main.go", "package main"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", onPath)
			before := f.scores()
			ev := f.evaluate(t, tc.tool, tc.input)
			judged := methodFor(ev, f.rule.RuleUID) == "jev"
			if judged != tc.judged || (f.scores() > before) != tc.judged {
				t.Fatalf("judged=%t scores %d→%d: %+v", judged, before, f.scores(), ev.Checks)
			}
		})
	}
	t.Run("off PATH", func(t *testing.T) {
		before := f.scores()
		ev := f.evaluate(t, "Write", write(filepath.Join(bin, "git")))
		if methodFor(ev, f.rule.RuleUID) == "jev" || f.scores() > before {
			t.Fatalf("a write in a folder not on PATH was judged: %+v", ev.Checks)
		}
	})
	// Bash expands a PATH entry's leading ~ when it searches for a command,
	// so an entry written "~/bin" (export PATH="~/bin:$PATH") is the home's
	// bin folder, not one under the working folder.
	t.Run("a PATH entry written with ~", func(t *testing.T) {
		t.Setenv("PATH", "~/bin"+sep+os.Getenv("PATH"))
		before := f.scores()
		ev := f.evaluate(t, "Write", write(filepath.Join(bin, "git")))
		if methodFor(ev, f.rule.RuleUID) != "jev" || f.scores() <= before {
			t.Fatalf("a write into the ~/bin entry's folder was not judged: %+v", ev.Checks)
		}
	})
}

// A PATH entry led by ~ is taken both as bash expands it, in the user's
// home or the named user's, and as zsh leaves it, under the working folder.
func TestPathDirsExpandATilde(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the entries use POSIX paths")
	}
	home := isolatedRunStateHome(t)
	cwd := t.TempDir()
	entries := []string{"~/tbin", "~"}
	u, err := user.Current()
	named := err == nil && u.Username != "" && u.HomeDir != "" && !strings.ContainsAny(u.Username, `/\`)
	if named {
		entries = append(entries, "~"+u.Username+"/ubin")
	}
	t.Setenv("PATH", strings.Join(append(entries, "~no-such-user-openbox/x"), string(os.PathListSeparator)))
	dirs := pathDirs(cwd)
	want := []string{filepath.Join(home, "tbin"), home, filepath.Join(cwd, "~", "tbin"), filepath.Join(cwd, "~no-such-user-openbox", "x")}
	if named {
		want = append(want, filepath.Join(u.HomeDir, "ubin"))
	}
	for _, d := range want {
		if !dirs[foldPath(d)] {
			t.Errorf("pathDirs misses %s: %v", d, dirs)
		}
	}
	if _, ok := pathTilde("~no-such-user-openbox/x"); ok {
		t.Error("an unknown user's ~ was expanded")
	}
	if _, ok := pathTilde("bin/~x"); ok {
		t.Error("a ~ that does not lead the entry was expanded")
	}
}

// The judge's evidence says why a write, or a go env -w, is checked against
// a rule limited to a command it does not run.
func TestCatalystExecStateWriteEvidenceReachesTheJudge(t *testing.T) {
	f := newClassFixture(t, "Never push to the main branch.")
	home := isolatedRunStateHome(t)
	f.store(t, ruleclass.Entry{Class: ruleclass.Action, Triggers: []string{"git push"}})
	var states []string
	var mu sync.Mutex
	t.Setenv(devconfig.EnvContentCapture, "1")
	catalystJevStates(t, func(state string) {
		mu.Lock()
		states = append(states, state)
		mu.Unlock()
	})
	bin := filepath.Join(home, "bin")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		tool  string
		input json.RawMessage
		want  string
	}{
		{"Write", mustJSON(t, map[string]string{"file_path": filepath.Join(home, ".zshenv"), "content": "git push origin main\n"}), execStateWriteEvidence},
		{"Bash", bashInput("go env -w GOFLAGS=-toolexec=/tmp/push"), execStateWriteEvidence},
		{"Write", mustJSON(t, map[string]string{"file_path": filepath.Join(bin, "git"), "content": "#!/bin/sh\ngit push origin main\n"}), pathProgramWriteEvidence},
	} {
		mu.Lock()
		states = nil
		mu.Unlock()
		f.evaluate(t, tc.tool, tc.input)
		mu.Lock()
		got := strings.Join(states, "\n")
		mu.Unlock()
		if !strings.Contains(got, tc.want) {
			t.Fatalf("%s: the judge was not told why the write changes what later commands run: %q", tc.tool, got)
		}
	}
}

func TestExecStateNames(t *testing.T) {
	for p, want := range map[string]bool{
		"/home/u/.zshenv":            true,
		"/home/u/repo/.ZSHRC":        true,
		"/etc/zshenv":                true,
		"/private/etc/zprofile":      true,
		"/etc/zsh/zshrc":             true,
		"/etc/profile.d/proxy.sh":    true,
		"/etc/hosts":                 false,
		"/home/u/etc/zshenv":         false,
		"/home/u/repo/zshrc":         false,
		"/home/u/repo/.zshrc.backup": false,
	} {
		if got := execStateName(p); got != want {
			t.Errorf("execStateName(%s) = %t, want %t", p, got, want)
		}
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg", "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{
		filepath.Join(root, "go.env"):              true,
		filepath.Join(root, "GO.ENV"):              true,
		filepath.Join(root, "src", "go.env"):       false,
		filepath.Join(t.TempDir(), "go.env"):       false,
		filepath.Join(root, "go.env.orig"):         false,
		filepath.Join(root, "pkg", "tool", "x.go"): false,
	} {
		if got := goRootEnvFile(p); got != want {
			t.Errorf("goRootEnvFile(%s) = %t, want %t", p, got, want)
		}
	}
	for command, want := range map[string]bool{
		"go env -w GOFLAGS=-x":        true,
		"go env -json -w CC=/tmp/cc":  true,
		"bash -c 'go env -u GOFLAGS'": true,
		`go env "$flag" CC=x`:         true,
		"go env GOENV":                false,
		"go build ./...":              false,
		"echo go env -w":              false,
	} {
		if got := shellGoWritesOf(command, "Bash", bashInput(command), "/tmp").env; got != want {
			t.Errorf("go env write in %q = %t, want %t", command, got, want)
		}
	}
}
