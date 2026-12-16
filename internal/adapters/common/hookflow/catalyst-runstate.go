package hookflow

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// execStateWriteEvidence tells the judge why a rule limited to some commands
// is checked against a write to a file other commands run or take settings
// from: the write itself runs nothing, but any later command may run what it
// adds.
const execStateWriteEvidence = "This write changes a shell startup file or Go's environment settings: a later command, even one that only reads, such as ls, or a go build, may run a command this write adds."

// pathProgramWriteEvidence tells the judge why a rule limited to some
// commands is checked against a write into a folder on PATH: a later
// command of the file's name may run it in place of the program it names.
const pathProgramWriteEvidence = "This write puts a file in a folder on the command search path (PATH): a later command of that name, even one that only reads, such as ls or git status, may run this file in place of the program it names."

// shellStartupNames are the startup files a shell runs on its own, in the
// home folder or in $ZDOTDIR, for every zsh and every login or interactive
// bash or sh. They are matched by name in any folder, since a later shell's
// ZDOTDIR cannot be known.
var shellStartupNames = map[string]bool{
	".zshenv": true, ".zprofile": true, ".zshrc": true, ".zlogin": true, ".zlogout": true,
	".bashrc": true, ".bash_profile": true, ".bash_login": true, ".bash_logout": true, ".profile": true,
}

// systemStartupNames are the system-wide startup files, read from /etc or
// /etc/zsh, that every shell of the matching kind runs.
var systemStartupNames = map[string]bool{
	"zshenv": true, "zprofile": true, "zshrc": true, "zlogin": true, "zlogout": true,
	"profile": true, "bashrc": true, "bash.bashrc": true,
}

// runStateWrite is the sentence the judge is given when a call writes what
// a later command runs, or "" when it writes none of it: a shell startup
// file or Go's environment settings (writesExecState, go env -w), a file in
// a folder on PATH (writesPathProgram, or a go build's output), or git's configuration, hooks or
// attribute drivers (writesGitRun). A rule limited to command prefixes skips
// the commands that run only themselves, so what those commands run on their
// own account is judged when it is written.
func runStateWrite(changes []constraints.FileChange, cwd, tool string, input []byte) string {
	var goWrites shellGoWrites
	if command, ok := shellcmd.FromToolInput(input); ok && !nativeFileTool(tool) {
		goWrites = shellGoWritesOf(command, tool, input, cwd)
	}
	if goWrites.env || writesExecState(changes, cwd) {
		return execStateWriteEvidence
	}
	if goWrites.pathProgram || writesPathProgram(changes, cwd) {
		return pathProgramWriteEvidence
	}
	if len(changes) > 0 && writesGitRun(changes, cwd) {
		return gitRunWriteEvidence
	}
	return ""
}

// writesExecState reports a change to a file that a later command runs or
// takes the commands it runs from, whatever command it is: a shell startup
// file (by name anywhere, every file in $ZDOTDIR, the system files in /etc,
// the files $BASH_ENV and $ENV name), Go's environment files, the user's and
// the go.env of a Go root (GOFLAGS, CC and -toolexec there run with every go
// build), ripgrep's configuration file
// ($RIPGREP_CONFIG_PATH, whose --pre runs a command), and the shell snapshot
// Claude Code sources before each command. A change whose destination is
// not known is left to writesGitRun, which counts it.
func writesExecState(changes []constraints.FileChange, cwd string) bool {
	files, dirs := execStatePaths()
	for _, c := range changes {
		for _, p := range []string{c.Path, c.CanonicalPath, c.OldPath, c.OldCanonicalPath} {
			if p == "" {
				continue
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(cwd, p)
			}
			if execStateName(p) || goRootEnvFile(p) {
				return true
			}
			f := foldPath(p)
			if files[f] {
				return true
			}
			for _, d := range dirs {
				if f == d || strings.HasPrefix(f, d+string(filepath.Separator)) {
					return true
				}
			}
		}
	}
	return false
}

// execStateName reports a shell startup file by its name: a per-user one in
// any folder, or a system one in /etc, /etc/zsh or /etc/profile.d.
func execStateName(p string) bool {
	p = filepath.Clean(p)
	base := strings.ToLower(filepath.Base(p))
	if shellStartupNames[base] {
		return true
	}
	dir := filepath.ToSlash(strings.ToLower(filepath.Dir(p)))
	dir = strings.TrimPrefix(dir, "/private")
	switch dir {
	case "/etc", "/etc/zsh":
		return systemStartupNames[base]
	case "/etc/profile.d":
		return true
	}
	return false
}

// execStatePaths are the files and folders, as foldPath gives them, whose
// place rather than name makes them run state: Go's environment files, the
// files the environment names, $ZDOTDIR and Claude Code's shell snapshots.
func execStatePaths() (files map[string]bool, dirs []string) {
	files = map[string]bool{}
	add := func(p string) {
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		files[foldPath(p)] = true
		files[foldPath(constraints.Canonical(p))] = true
	}
	addDir := func(p string) {
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		dirs = append(dirs, foldPath(p), foldPath(constraints.Canonical(p)))
	}
	home, _ := os.UserHomeDir()
	// Go reads $GOENV, or go/env in the user configuration folder: on macOS
	// ~/Library/Application Support, elsewhere $XDG_CONFIG_HOME or ~/.config.
	if v := os.Getenv("GOENV"); v != "" && v != "off" {
		add(expandHome(v, home))
	}
	if dir, err := os.UserConfigDir(); err == nil {
		add(filepath.Join(dir, "go", "env"))
	}
	if home != "" {
		add(filepath.Join(home, "Library", "Application Support", "go", "env"))
		add(filepath.Join(home, ".config", "go", "env"))
	}
	// Go also reads go.env in its root, for any setting the user file does
	// not make.
	for _, root := range goRoots(home) {
		add(filepath.Join(root, "go.env"))
	}
	for _, name := range []string{"BASH_ENV", "ENV", "RIPGREP_CONFIG_PATH"} {
		add(expandHome(os.Getenv(name), home))
	}
	addDir(expandHome(os.Getenv("ZDOTDIR"), home))
	claude := os.Getenv("CLAUDE_CONFIG_DIR")
	if claude == "" && home != "" {
		claude = filepath.Join(home, ".claude")
	}
	if claude != "" {
		addDir(filepath.Join(expandHome(claude, home), "shell-snapshots"))
	}
	return files, slices.Compact(dirs)
}

// goInstallRoots are the folders Go is commonly installed in: the official
// installers', Homebrew's, the Linux packages' and the snap's.
var goInstallRoots = []string{
	"/usr/local/go", "/opt/homebrew/opt/go/libexec", "/usr/local/opt/go/libexec",
	"/usr/lib/go", "/usr/lib/golang", "/usr/share/go", "/snap/go/current",
	`C:\Program Files\Go`, `C:\Go`,
}

// goRoots are the Go roots whose go.env a later go command may read,
// found as cmd/go finds its own: $GOROOT; else the root of the go on PATH,
// two or three folders above it, as found and with links resolved, where a
// pkg/tool folder marks it; and the common install roots and the
// golang.org/dl installs in ~/sdk. No go command is run.
func goRoots(home string) []string {
	var roots []string
	if v := os.Getenv("GOROOT"); v != "" {
		roots = append(roots, filepath.Clean(expandHome(v, home)))
	}
	if exe, err := exec.LookPath("go"); err == nil {
		if abs, err := filepath.Abs(exe); err == nil {
			candidates := []string{abs}
			if real, err := filepath.EvalSymlinks(abs); err == nil && real != abs {
				candidates = append(candidates, real)
			}
			for _, c := range candidates {
				for _, up := range []string{"../..", "../../.."} {
					if dir := filepath.Join(c, up); isGoRoot(dir) {
						roots = append(roots, dir)
					}
				}
			}
		}
	}
	roots = append(roots, goInstallRoots...)
	if home != "" {
		if sdks, err := filepath.Glob(filepath.Join(home, "sdk", "go*")); err == nil {
			roots = append(roots, sdks...)
		}
	}
	return roots
}

// goRootEnvFile reports a go.env file in a folder cmd/go takes for a Go
// root (isGoRoot), wherever it is: a toolchain GOTOOLCHAIN switches to runs
// from the module cache, and reads the go.env there.
func goRootEnvFile(p string) bool {
	return strings.EqualFold(filepath.Base(p), "go.env") && isGoRoot(filepath.Dir(p))
}

// isGoRoot reports a folder with a pkg/tool folder in it, the mark cmd/go
// looks for.
func isGoRoot(dir string) bool {
	fi, err := os.Stat(filepath.Join(dir, "pkg", "tool"))
	return err == nil && fi.IsDir()
}

// writesPathProgram reports a change that creates or replaces a file in a
// folder on PATH (pathDirs), or one whose destination is that folder (a
// copy into it): a later command of that name may run it in place of the
// program it names. Removing a file adds nothing to run, so a deletion is
// not one; nor is a write in a folder below a PATH folder.
func writesPathProgram(changes []constraints.FileChange, cwd string) bool {
	var dirs map[string]bool
	for _, c := range changes {
		if c.Op == constraints.OpDelete {
			continue
		}
		for _, p := range []string{c.Path, c.CanonicalPath} {
			if p == "" {
				continue
			}
			if dirs == nil {
				dirs = pathDirs(cwd)
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(cwd, p)
			}
			if f := foldPath(p); dirs[f] || dirs[filepath.Dir(f)] {
				return true
			}
		}
	}
	return false
}

// pathDirs are the folders on the session's PATH, as foldPath gives them,
// as written and with links resolved. An empty entry is the working
// folder, and a relative one (./node_modules/.bin) is placed in cwd. An
// entry led by ~ is also taken as bash takes it when it searches for a
// command, with the ~ expanded (pathTilde); zsh takes it as written.
func pathDirs(cwd string) map[string]bool {
	dirs := map[string]bool{}
	add := func(dir string) {
		if !filepath.IsAbs(dir) {
			if cwd == "" {
				return
			}
			dir = filepath.Join(cwd, dir)
		}
		dirs[foldPath(dir)] = true
		dirs[foldPath(constraints.Canonical(dir))] = true
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			dir = "."
		}
		add(dir)
		if expanded, ok := pathTilde(dir); ok {
			add(expanded)
		}
	}
	return dirs
}

// pathTilde is a PATH entry led by ~ as bash expands it to search for a
// command: ~ and ~/dir are in the user's home ($HOME), ~name and ~name/dir
// in that user's. ok is false when the entry has no ~ to expand or the user
// is unknown, as bash then keeps the entry as written.
func pathTilde(dir string) (string, bool) {
	rest, ok := strings.CutPrefix(dir, "~")
	if !ok {
		return "", false
	}
	name, sub, _ := strings.Cut(rest, "/")
	var home string
	if name == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		home = h
	} else {
		u, err := user.Lookup(name)
		if err != nil || u.HomeDir == "" {
			return "", false
		}
		home = u.HomeDir
	}
	return filepath.Join(home, sub), true
}

// shellGoWrites are the run state a shell command's go calls write: Go's
// environment file (go env -w or -u) and a program in a PATH folder (a go
// build whose output lands in one). go build counts as running only itself
// (shellcmd.RunsOnlyItself), so its output is judged here; the compilers,
// go install and pip install already count as running other programs.
type shellGoWrites struct {
	env, pathProgram bool
}

// shellGoWritesOf reads command's go calls in the folder it starts in
// (constraints.ShellRunDir). A word that cannot be read may be either.
func shellGoWritesOf(command, tool string, input []byte, cwd string) shellGoWrites {
	dir, resolved := constraints.ShellRunDir(tool, input, cwd)
	if !resolved {
		dir = ""
	}
	home, _ := os.UserHomeDir()
	p := shellcmd.Parse(command, dir, home)
	var out shellGoWrites
	var dirs map[string]bool
	for _, call := range p.Calls {
		if call.Name != "go" {
			continue
		}
		if goEnvCall(call) {
			out.env = true
		}
		if output, ok := goBuildOutput(call); ok {
			if dirs == nil {
				dirs = pathDirs(cwd)
			}
			if inPathDir(output, call, dirs) {
				out.pathProgram = true
			}
		}
	}
	return out
}

// goEnvCall reports a go env -w or -u call, which writes Go's environment
// file. A word that cannot be read may be either.
func goEnvCall(call shellcmd.Call) bool {
	env := slices.Index(call.Argv, "env")
	if env < 0 {
		return false
	}
	for i := env + 1; i < len(call.Argv); i++ {
		if slices.Contains(call.NonLiteral, i) {
			return true
		}
		switch flag, _, _ := strings.Cut(call.Argv[i], "="); flag {
		case "-w", "--w", "-u", "--u":
			return true
		}
	}
	return false
}

// goBuildOutput is where a go build call writes its program: the value of
// its -o flag (-o x, -o=x, --o x or --o=x), or "" for none, which builds a
// single main package's program in the folder it runs in. It is "?" for a
// word that cannot be read. ok is false for any other call.
func goBuildOutput(call shellcmd.Call) (output string, ok bool) {
	if len(call.Operands) == 0 || call.Operands[0] != "build" {
		return "", false
	}
	for i := 1; i < len(call.Argv); i++ {
		if slices.Contains(call.NonLiteral, i) {
			return "?", true
		}
		flag, value, attached := strings.Cut(call.Argv[i], "=")
		if flag != "-o" && flag != "--o" {
			continue
		}
		if attached {
			return value, true
		}
		if i+1 >= len(call.Argv) || slices.Contains(call.NonLiteral, i+1) {
			return "?", true
		}
		return call.Argv[i+1], true
	}
	return "", true
}

// inPathDir reports a go build output that is a PATH folder or a file in
// one, placed in the folder call runs in; with no output, that folder
// itself. An output that cannot be read or placed may be one.
func inPathDir(output string, call shellcmd.Call, dirs map[string]bool) bool {
	if output == "?" || (call.Cwd == "" && !filepath.IsAbs(output)) {
		return true
	}
	folderOnly := output == ""
	if !filepath.IsAbs(output) {
		output = filepath.Join(call.Cwd, output)
	}
	for _, p := range []string{filepath.Clean(output), constraints.Canonical(output)} {
		f := foldPath(p)
		if dirs[f] || (!folderOnly && dirs[filepath.Dir(f)]) {
			return true
		}
	}
	return false
}
