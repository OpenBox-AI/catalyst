package shellcmd

import (
	"strings"
)

// RunsOnlyItself reports a call that, as written, runs its own program and
// no other command: a program on a list of those known not to start one
// the way they are invoked here. Any program missing from the list, or
// invoked with a word or option that can make it start one, is not.
//
// The list is:
//   - the read-only programs (ReadsOnly: cat, head, tail, wc, grep, rg
//     without --pre, ls, find without an action that runs or writes,
//     echo, test, pwd, jq, diff, printf without -v, git's reading
//     subcommands, …);
//   - cd, pushd and popd;
//   - sed, in place or not, whose script neither runs a command (the e
//     command, s///e) nor writes a file (w, s///w), and is not read from a
//     file;
//   - git's local subcommands in gitLocal, with only the global options a
//     reading subcommand may take (no -c, --config-env or --exec-path);
//   - go build and go vet without an option that names a program to run
//     (-toolexec, -vettool, -exec, -compiler, -gccgoflags, an external
//     linker or archiver in -ldflags);
//   - a shell fed a here-document that Parse read as calls of their own.
//
// The call must also run as named (RunsAsNamed). What a listed program does
// on its own account is outside this: a git hook or git's configured
// helpers (an external diff, a pager, a filter), and an environment the
// command does not set, are the repository's and the user's state when the
// command runs, not words of the command.
func RunsOnlyItself(c Call) bool {
	if !RunsAsNamed(c) {
		return false
	}
	bare := c
	bare.Wrappers = nil // RunsAsNamed accepted them; ReadsOnly would refuse any
	switch c.Name {
	case "cd", "pushd", "popd":
		return true
	case "sed":
		return sedRunsOnlyItself(c)
	case "git":
		return gitRunsOnlyItself(bare)
	case "go":
		return goBuildsOnly(c)
	}
	return parsedHeredocScript(c) || ReadsOnly(bare)
}

// sedRunsOnlyItself reports a sed whose every word is literal and whose
// script, given on the command line, neither runs a command nor writes a
// file: sedReadsOnly without its refusal of -i.
func sedRunsOnlyItself(c Call) bool {
	script, literal, fromFile, _ := sedParts(c)
	if !c.Literal || !literal || fromFile {
		return false
	}
	writes, _, runs, ok := sedScript(script)
	return ok && !runs && len(writes) == 0
}

// RunsAsNamed reports a call whose program is the one its name says, with
// nothing around it that may swap the program or have it run a command: a
// literal bare name (not a path, which may be any script), not a command
// line xargs builds from its input, under only wrappers that run the
// program as given (transparentWrapper), and given no variable but an
// inert one (InertVar).
func RunsAsNamed(c Call) bool {
	if !c.NameLiteral() || strings.ContainsAny(c.Argv[0], `/\`) || c.InputScript {
		return false
	}
	for _, w := range c.Wrappers {
		if !transparentWrapper(w) {
			return false
		}
	}
	for _, v := range c.Vars {
		if !InertVar(v.Name) {
			return false
		}
	}
	return true
}

// transparentWrapper reports a wrapper Parse stripped that runs the program
// after it as given: a prefix assignment (its variable is judged on its
// own), a shell's -c or here-document script and eval (Parse read them),
// and the wrappers that only time, renice, detach, buffer or elevate the
// program. env (which can search another PATH or clear it), xargs (which
// adds words from its input), python -m (which runs a module named like
// the program) and busybox are not.
func transparentWrapper(w string) bool {
	switch {
	case strings.HasSuffix(w, "="), strings.HasSuffix(w, " -c"), strings.HasSuffix(w, " <<"), w == "eval":
		return true
	}
	switch w {
	case "time", "nice", "timeout", "nohup", "stdbuf", "builtin", "noglob", "command", "exec", "sudo", "doas":
		return true
	}
	return false
}

// inertVars are environment variables that change how a program formats
// its output or what it builds for, never which program runs or what it
// runs.
var inertVars = map[string]bool{
	"LANG": true, "LANGUAGE": true, "TZ": true, "TERM": true, "COLUMNS": true, "LINES": true,
	"NO_COLOR": true, "FORCE_COLOR": true, "CLICOLOR": true, "CLICOLOR_FORCE": true,
	"GOOS": true, "GOARCH": true, "CGO_ENABLED": true,
}

// zshSearchArrays are zsh's lower-case arrays tied to a search path or
// naming functions the shell runs on its own.
var zshSearchArrays = map[string]bool{"path": true, "fpath": true, "cdpath": true, "manpath": true, "module_path": true}

// InertVar reports a variable that a command may set without changing which
// program a later call runs or making one run a command: a locale, the
// terminal's size and colour, a Go build target, or a lower-case shell
// variable (the environment's own are upper-case), other than zsh's arrays
// tied to a search path and its hook-function arrays (precmd_functions).
// Anything else (PATH, LD_PRELOAD, BASH_ENV, GIT_*, PAGER, EDITOR, HOME, a
// tool's options variable) may.
func InertVar(name string) bool {
	if inertVars[name] || strings.HasPrefix(name, "LC_") {
		return true
	}
	if name == "" || zshSearchArrays[name] || strings.HasSuffix(name, "_functions") {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

// gitLocal are git subcommands that change only the local repository and
// its working tree and take no option that names a command to run. Their
// hooks (commit's pre-commit) and git's configured helpers are the
// repository's state, not the command's words. Subcommands that reach a
// remote (fetch, pull, clone, ls-remote: --upload-pack), run a command
// (rebase -x, bisect run, difftool -x, submodule foreach), pick a merge
// strategy program (merge, cherry-pick, revert -s) or set up hooks or
// configuration (init --template, config, worktree) are not here.
var gitLocal = map[string]bool{
	"add": true, "commit": true, "checkout": true, "switch": true, "restore": true, "reset": true,
	"stash": true, "branch": true, "tag": true, "mv": true, "rm": true, "clean": true, "apply": true,
	"check-attr": true,
}

// gitRunsOnlyItself reports a git call with a literal subcommand that is
// local (gitLocal) or only reads (ReadsOnly), with no global option beyond
// those a reading subcommand may take: no -c, --config-env or --exec-path,
// which set an alias or run what they name.
func gitRunsOnlyItself(c Call) bool {
	if len(c.Operands) == 0 || !c.OperandLiteral(0) {
		return false
	}
	for f := range c.Flags {
		if g, ok := strings.CutPrefix(f, "git:"); ok && !gitReadGlobals[g] {
			return false
		}
	}
	return gitLocal[c.Operands[0]] || ReadsOnly(c)
}

// goRunFlags are go build and go vet options that name a program the go
// command runs: a tool wrapper, a vet tool, a test binary launcher, another
// compiler, gccgo's flags.
var goRunFlags = map[string]bool{"toolexec": true, "vettool": true, "exec": true, "compiler": true, "gccgoflags": true}

// goBuildsOnly reports go build or go vet with every word literal and no
// option that runs a program of its own (goRunFlags, or -ldflags naming an
// external linker or archiver). The build compiles and links; it runs no
// code of the package (go generate and tests are other subcommands).
func goBuildsOnly(c Call) bool {
	if !c.Literal || len(c.Operands) == 0 || (c.Operands[0] != "build" && c.Operands[0] != "vet") {
		return false
	}
	for _, a := range c.Argv[1:] {
		if strings.Contains(a, "-extld") || strings.Contains(a, "-extar") {
			return false
		}
		name, isFlag := strings.CutPrefix(a, "-")
		if !isFlag {
			continue
		}
		name, _, _ = strings.Cut(strings.TrimPrefix(name, "-"), "=")
		if goRunFlags[name] {
			return false
		}
	}
	return true
}
