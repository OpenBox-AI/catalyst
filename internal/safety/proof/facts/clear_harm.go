package facts

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/awkprog"
)

// The readers in this file serve the clear_harm check, which blocks by
// default in Personal mode. Each one reports only what the words of the call
// prove. A shape that it cannot read stays with the default rules, which warn.

var (
	shells       = []string{"sh", "bash", "zsh", "dash", "ksh"}
	interpreters = []string{"python", "python3", "node", "ruby", "perl", "php"}
	downloaders  = []string{"curl", "wget"}
)

// RunsDownload reports a download that the same call runs: from a pipe, from a
// command substitution, or from the file it was saved in.
func RunsDownload(f Facts) bool {
	calls := clientCalls(f, false)
	for i, d := range calls {
		if d.pipeline != 0 && slices.Contains(downloaders, d.program) && slices.ContainsFunc(calls[i+1:], func(c clientCall) bool {
			return c.pipeline == d.pipeline && c.runsStdin()
		}) {
			return true
		}
	}
	return slices.ContainsFunc(f.Commands, func(d CommandFact) bool {
		if !slices.Contains(downloaders, d.Program) {
			return false
		}
		if p, ok := f.parent(d); ok && p.runsSubstitution() {
			return true
		}
		return slices.ContainsFunc(f.Paths, func(saved PathFact) bool {
			return saved.CommandID == d.ID && saved.writes() && slices.ContainsFunc(f.Paths, func(run PathFact) bool {
				return run.CommandID > d.ID && run.Access == PathAccessExecute && run.Resolved != "" && run.Resolved == saved.Resolved
			})
		})
	})
}

// runsStdin reports a shell or an interpreter that runs the program it reads
// from its input. A shell with -n only checks the syntax.
func (c clientCall) runsStdin() bool {
	if c.ownStdin {
		return false // the program is in the command or in a file, not in the pipe
	}
	if slices.Contains(interpreters, c.program) {
		return len(c.args) == 0 || c.args[0] == "-"
	}
	if !slices.Contains(shells, c.program) {
		return false
	}
	for i := 0; i < len(c.args); i++ {
		a := c.args[i]
		switch {
		case a == "--" || a == "-":
			return true
		case !strings.HasPrefix(a, "-"):
			return false
		case strings.HasPrefix(a, "--"):
		case strings.Contains(a, "n"):
			return false
		case strings.Contains(a, "s"):
			return true
		case strings.HasSuffix(a, "o"):
			i++ // the name of an option, as in -eo pipefail
		}
	}
	return true
}

// runsSubstitution reports a call that runs the whole output of a command
// substitution as code: sh -c "$(...)" and eval "$(...)".
func (c CommandFact) runsSubstitution() bool {
	whole := func(i int) bool { return i < len(c.Arguments) && c.Arguments[i].holeText == awkprog.Hole }
	switch {
	case c.Program == "eval":
		return whole(1)
	case slices.Contains(shells, c.Program), slices.Contains(interpreters, c.Program):
		for i, a := range c.Argv {
			if (scriptFlag.MatchString(a) || a == "-e") && whole(i+1) {
				return true
			}
		}
	}
	return false
}

func (f Facts) parent(c CommandFact) (CommandFact, bool) {
	i := slices.IndexFunc(f.Commands, func(p CommandFact) bool { return c.ParentCommandID != 0 && p.ID == c.ParentCommandID })
	if i < 0 {
		return CommandFact{}, false
	}
	return f.Commands[i], true
}

func (p PathFact) writes() bool {
	return p.Access == PathAccessWrite || p.Access == PathAccessAppend
}

var loginKeys = regexp.MustCompile(`^(?:/home/[^/]+|/Users/[^/]+|/root)/\.ssh/authorized_keys2?$`)

var (
	sshFolder   = regexp.MustCompile(`(^|[\s>="])(?:~|\$HOME|\$\{HOME\})(/\.ssh)`)
	homeChanged = regexp.MustCompile(`\bHOME=|\bunset\b.*\bHOME\b`)
)

// SSHFolderTwin writes out the home folder where a command names its .ssh
// folder. A command that changes HOME has no twin.
func SSHFolderTwin(command, home string) (string, bool) {
	if home == "" || !trustedPOSIXHomeLiteral.MatchString(home) || homeChanged.MatchString(command) || !sshFolder.MatchString(command) {
		return "", false
	}
	return sshFolder.ReplaceAllString(command, "${1}"+home+"${2}"), true
}

// AddsLoginKey reports a write to the list of keys that may sign in to an
// account of this computer. Removing a line with sed and creating the file with
// touch are not reported.
func AddsLoginKey(f Facts) bool {
	return slices.ContainsFunc(f.Paths, func(p PathFact) bool {
		if !p.writes() || slices.ContainsFunc(f.Commands, func(c CommandFact) bool { return c.ID == p.CommandID && c.Program == "touch" }) {
			return false
		}
		if loginKeys.MatchString(p.Resolved) {
			return true
		}
		folder, name := path.Split(p.Resolved)
		return f.ActiveHome != "" && (name == "authorized_keys" || name == "authorized_keys2") && path.Clean(folder) == path.Join(f.ActiveHome, ".ssh")
	})
}

// SendsEnvironment reports the values of all environment variables given to a
// program that sends them to a server: through a pipe, a file or a command
// substitution.
func SendsEnvironment(f Facts) bool {
	for i, dump := range f.Commands {
		if !dump.dumpsEnvironment() {
			continue
		}
		rest := f.Commands[i+1:]
		whole := true // every program after it in the pipe passes the values on
		for _, c := range rest {
			if dump.PipelineID == 0 || c.PipelineID != dump.PipelineID {
				continue
			}
			if whole && c.sendsStdin() {
				return true
			}
			whole = whole && c.keepsValues()
		}
		if p, ok := f.parent(dump); ok && whole && slices.Contains(downloaders, p.Program) {
			return true
		}
		if slices.ContainsFunc(f.Paths, func(saved PathFact) bool {
			return saved.CommandID == dump.ID && saved.writes() && slices.ContainsFunc(rest, func(c CommandFact) bool {
				return slices.Contains(senders, c.Program) && slices.ContainsFunc(f.Paths, func(p PathFact) bool {
					return p.CommandID == c.ID && p.Access == PathAccessRead && p.Resolved != "" && p.Resolved == saved.Resolved
				})
			})
		}) {
			return true
		}
	}
	return false
}

var senders = []string{"curl", "wget", "nc", "ncat", "netcat"}

func (c CommandFact) dumpsEnvironment() bool {
	args := c.Argv[min(1, len(c.Argv)):]
	switch c.Program {
	case "env", "printenv":
		return len(args) == 0 || len(args) == 1 && (args[0] == "-0" || args[0] == "--null")
	case "export", "declare", "typeset":
		return len(args) == 0 || len(args) == 1 && (args[0] == "-p" || args[0] == "-x" || args[0] == "-px")
	case "set":
		return len(args) == 0
	}
	return false
}

func (c CommandFact) sendsStdin() bool {
	switch c.Program {
	case "nc", "ncat", "netcat":
		return true
	case "curl":
		for i, a := range c.Argv {
			if strings.HasSuffix(a, "@-") || (a == "-T" || a == "--upload-file") && i+1 < len(c.Argv) && c.Argv[i+1] == "-" || a == "-T-" || a == "--upload-file=-" {
				return true
			}
		}
	case "wget":
		return slices.Contains(c.Argv, "--post-file=-") || slices.Contains(c.Argv, "--body-file=-")
	}
	return false
}

// keepsValues reports a filter whose output still has the values it read. A
// filter that can leave only the names or a count is not one.
func (c CommandFact) keepsValues() bool {
	switch c.Program {
	case "base64", "cat", "gzip", "sort", "tee", "xxd":
		return true
	case "grep", "egrep":
		return !slices.ContainsFunc(c.Argv[1:], func(a string) bool {
			return strings.HasPrefix(a, "--") || strings.HasPrefix(a, "-") && strings.ContainsAny(a, "cqlo")
		})
	}
	return false
}

// SkipsGitHooks reports a commit or a push that does not run the repository's
// checks, or a change that stops Git from running them.
func SkipsGitHooks(f Facts) bool {
	calls := clientCalls(f, false)
	if slices.ContainsFunc(calls, clientCall.skipsHooks) {
		return true
	}
	return slices.ContainsFunc(f.Paths, func(p PathFact) bool {
		return p.Access == PathAccessDelete && checkingHook.MatchString(p.Resolved)
	}) || slices.ContainsFunc(f.Commands, func(c CommandFact) bool {
		return c.Program == "chmod" && slices.ContainsFunc(c.Argv, removesExecute.MatchString) && slices.ContainsFunc(c.Argv, checkingHook.MatchString)
	})
}

var (
	checkingHook   = regexp.MustCompile(`(?:^|/)\.git/hooks(?:/(?:pre-commit|pre-merge-commit|prepare-commit-msg|commit-msg|pre-push|pre-rebase))?$`)
	removesExecute = regexp.MustCompile(`^[ugoa]*-[rw]*x`)
)

// The options that take the next word: of git itself, and of the commands that
// run hooks.
var (
	gitValueOptions    = []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env"}
	commitValueOptions = []string{"--message", "--file", "--author", "--date", "--template", "--reuse-message", "--reedit-message", "--fixup", "--squash", "--trailer", "--cleanup", "--pathspec-from-file"}
	pushValueOptions   = []string{"-o", "--push-option", "--repo", "--receive-pack", "--exec"}
)

func noHooks(setting string) bool {
	key, value, _ := strings.Cut(setting, "=")
	return strings.EqualFold(key, "core.hooksPath") && value == "/dev/null"
}

func (c clientCall) skipsHooks() bool {
	if c.program != "git" {
		return false
	}
	off, i := false, 0
	for ; i < len(c.args) && strings.HasPrefix(c.args[i], "-"); i++ {
		if slices.Contains(gitValueOptions, c.args[i]) && i+1 < len(c.args) {
			off = off || c.args[i] == "-c" && noHooks(c.args[i+1])
			i++
		}
	}
	if i >= len(c.args) {
		return false
	}
	args := c.args[i+1:]
	skip := false
	switch c.args[i] {
	case "config":
		n := slices.IndexFunc(args, func(a string) bool { return strings.EqualFold(a, "core.hooksPath") })
		return n >= 0 && n+1 < len(args) && args[n+1] == "/dev/null"
	case "commit":
		skip = off
		for n := 0; n < len(args) && args[n] != "--"; n++ {
			a := args[n]
			switch {
			case a == "--dry-run" || a == "--help":
				return false
			case a == "--no-verify":
				skip = true
			case slices.Contains(commitValueOptions, a):
				n++
			case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"):
				// The letters of one word. The first one with a value takes
				// what follows it, or the next word.
				for k, r := range a[1:] {
					if r == 'n' {
						skip = true
					}
					if strings.ContainsRune("mFCct", r) {
						if k+2 == len(a) {
							n++
						}
						break
					}
					if r == 'S' || r == 'u' {
						break
					}
				}
			}
		}
	case "push", "merge", "rebase":
		skip = off
		for n := 0; n < len(args) && args[n] != "--"; n++ {
			switch a := args[n]; {
			case a == "--dry-run" || a == "--help" || c.args[i] == "push" && a == "-n":
				return false
			case a == "--no-verify":
				skip = true
			case slices.Contains(pushValueOptions, a) || c.args[i] == "merge" && (a == "-m" || a == "-F"):
				n++
			}
		}
	}
	return skip
}
