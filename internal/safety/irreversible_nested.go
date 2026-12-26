package safety

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// judge answers, for the calls of one parsed command, whether one has an effect
// a snapshot cannot undo. strict is the goal path's rule: a call that is not
// shown reversible counts as irreversible, so a command the parser could not
// read, or a program that runs one it cannot read, is irreversible too. Without
// it only what the text proves is reported.
type judge struct {
	home string
	// tree is the folder the session works in: where "inside the work tree"
	// ends.
	tree   string
	strict bool
	// vars are the variables a wrapper gave the script being judged.
	vars []shellcmd.VarAssign
	// held collects the local effects of a held call. It is nil elsewhere.
	held *LocalEffects
}

// calls is the first reason a call of p is irreversible. nested is the program
// that runs p as its command line, when p was read out of one.
func (j judge) calls(p shellcmd.Parsed, nested *shellcmd.Nested) string {
	if p.Unavailable {
		if j.strict {
			return "a shell command that cannot be read (" + p.Reason + ")"
		}
		return ""
	}
	if j.held != nil {
		j.held.assigns(p)
	}
	j.vars = append(slices.Clone(j.vars), p.Vars...)
	for _, c := range p.Calls {
		if j.strict {
			if !c.NameLiteral() {
				return "a command whose name cannot be read"
			}
			if c.InputScript {
				return "xargs builds the command line of " + c.Name + " from its input"
			}
			switch c.Name {
			case "eval":
				return "eval runs a command that cannot be read"
			case "source", ".":
				return c.Name + " runs a script that is not part of the call"
			}
			if nested != nil && nested.Foreign(c) {
				return nested.Program + " runs " + c.Name + ", which is not read as a shell command"
			}
		}
		if r := j.call(c); r != "" {
			return r
		}
	}
	return ""
}

// nested is a program that runs another command (cmd /c, pwsh -Command, watch,
// parallel, setsid, find -exec): the command it runs is judged as a call of its
// own, and one that cannot be read is irreversible on the goal path.
func (j judge) nested(c shellcmd.Call, n shellcmd.Nested) string {
	if !n.Readable {
		if j.strict {
			return n.Reason
		}
		return ""
	}
	inner := j
	inner.vars = append(slices.Clone(j.vars), c.Vars...)
	for _, script := range n.Scripts {
		readings := []string{script}
		if n.Dialect != shellcmd.DialectSh {
			readings = backslashReadings(script)
		}
		for _, reading := range readings {
			if r := inner.calls(shellcmd.Parse(reading, c.Cwd, j.home), &n); r != "" {
				return n.Program + " runs " + r
			}
		}
	}
	return ""
}

// carrier is how a git config value or a variable makes git run a command.
type carrier int

const (
	notCarried carrier = iota
	// carriedShell: the value is a command line git runs through the shell
	// (a pager, an editor, a diff or merge driver, a filter).
	carriedShell
	// carriedSSH: the value is the ssh command git reaches a remote with.
	carriedSSH
	// carriedHelper: the value is `!command line`, or the name of a helper
	// program (credential.helper, submodule.<name>.update).
	carriedHelper
	// carriedAlias: only an `!command line` value runs a command.
	carriedAlias
	// carriedScripts: the value is a folder of scripts git runs (hooks), or
	// a file of configuration that can carry any of the above.
	carriedScripts
	// carriedExt: the value (always, user, never) is the policy for a
	// protocol, and for ext it decides whether git may run a command named in
	// a URL.
	carriedExt
	// carriedExtList: the value is the colon-separated list of protocols git
	// may use.
	carriedExtList
)

// configCarrier says whether the git config key's value is run as a command.
func configCarrier(key string) carrier {
	k := strings.ToLower(key)
	switch k {
	case "core.pager", "core.editor", "sequence.editor", "core.askpass", "core.gitproxy", "core.fsmonitor",
		"core.alternaterefscommand", "diff.external", "gpg.program", "web.browser", "uploadpack.packobjectshook":
		return carriedShell
	case "core.sshcommand":
		return carriedSSH
	case "core.hookspath", "include.path":
		return carriedScripts
	case "protocol.allow", "protocol.ext.allow":
		return carriedExt
	}
	section, _, _ := strings.Cut(k, ".")
	last := k[strings.LastIndexByte(k, '.')+1:]
	switch {
	case section == "alias":
		return carriedAlias
	case section == "credential" && last == "helper", section == "submodule" && last == "update":
		return carriedHelper
	case section == "includeif" && last == "path":
		return carriedScripts
	case section == "pager",
		section == "diff" && (last == "command" || last == "textconv"),
		section == "merge" && last == "driver",
		section == "filter" && (last == "clean" || last == "smudge" || last == "process"),
		section == "gpg" && last == "program",
		section == "remote" && (last == "receivepack" || last == "uploadpack"),
		slices.Contains([]string{"mergetool", "difftool", "guitool", "man", "browser", "trailer"}, section) && (last == "cmd" || last == "path" || last == "command"):
		return carriedShell
	}
	return notCarried
}

// envCarrier says whether the variable's value is run as a command by git.
func envCarrier(name string) carrier {
	switch name {
	case "GIT_PAGER", "PAGER", "GIT_EDITOR", "EDITOR", "VISUAL", "GIT_SEQUENCE_EDITOR", "GIT_EXTERNAL_DIFF", "GIT_ASKPASS",
		"SSH_ASKPASS", "GIT_PROXY_COMMAND":
		return carriedShell
	case "GIT_SSH_COMMAND", "GIT_SSH":
		return carriedSSH
	case "GIT_ALLOW_PROTOCOL":
		return carriedExtList
	case "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG", "GIT_EXEC_PATH", "GIT_TEMPLATE_DIR":
		return carriedScripts
	}
	return notCarried
}

// gitCarriedCommand reads a git call for the commands its configuration runs:
// `-c key=value`, a variable the call has (NAME=v git, env NAME=v git, an
// earlier export), and `git config key value`, which stores one for later.
// Each value is read as a command line and judged as a call; one that cannot be
// read is irreversible on the goal path.
func (j judge) gitCarriedCommand(c shellcmd.Call) string {
	if r := gitExtURL(c); r != "" {
		return r
	}
	for i, kv := range c.FlagArgs["git:c"] {
		if key, val, hasVal := strings.Cut(kv, "="); hasVal {
			if kind := configCarrier(key); kind != notCarried && kind != carriedAlias {
				if r := j.carried("git -c "+key, kind, val, c.FlagArgLiteral("git:c", i), c.Cwd); r != "" {
					return r
				}
			}
		}
	}
	for _, kv := range c.FlagArgs["git:config-env"] {
		// The value is in an environment variable, which the call does not show.
		if key, _, _ := strings.Cut(kv, "="); configCarrier(key) != notCarried && configCarrier(key) != carriedAlias && j.strict {
			return "git --config-env " + key + " takes a command from the environment"
		}
	}
	for _, v := range slices.Concat(j.vars, c.Vars) {
		if kind := envCarrier(v.Name); kind != notCarried {
			if r := j.carried(v.Name, kind, v.Value, v.Literal, c.Cwd); r != "" {
				return r
			}
		}
	}
	for _, o := range shellcmd.GitOptionCommands(c) {
		if r := j.carried("git "+c.Operands[0]+" "+o.Option, carriedShell, o.Script, o.Readable, c.Cwd); r != "" {
			return r
		}
	}
	if dirs := c.FlagArgs["git:exec-path"]; len(dirs) > 0 {
		if r := j.carried("git --exec-path", carriedScripts, dirs[len(dirs)-1], c.FlagArgLiteral("git:exec-path", len(dirs)-1), c.Cwd); r != "" {
			return r
		}
	}
	return j.gitConfigWrite(c)
}

// gitConfigWrite is `git config <key> <value>` for a key whose value git runs.
func (j judge) gitConfigWrite(c shellcmd.Call) string {
	if len(c.Operands) < 2 || c.Operands[0] != "config" {
		return ""
	}
	for _, mode := range []string{"get", "get-all", "get-regexp", "get-urlmatch", "list", "l", "unset", "unset-all", "remove-section", "rename-section", "get-color", "get-colorbool", "edit", "e"} {
		if c.Flags[mode] {
			return ""
		}
	}
	ops := c.Operands[1:]
	idx := 1
	if ops[0] == "set" && len(ops) > 1 {
		ops, idx = ops[1:], 2
	}
	if len(ops) < 2 {
		return ""
	}
	if !c.OperandLiteral(idx) {
		if j.strict {
			return "git config sets a key that cannot be read"
		}
		return ""
	}
	kind := configCarrier(ops[0])
	if kind == notCarried {
		return ""
	}
	if r := j.carried("git config "+ops[0], kind, ops[1], c.OperandLiteral(idx+1), c.Cwd); r != "" {
		return r
	}
	return ""
}

var sshPrograms = map[string]bool{"ssh": true, "plink": true, "tortoiseplink": true}

// carried judges the command a value makes git run. what names it in the
// reason.
func (j judge) carried(what string, kind carrier, value string, literal bool, cwd string) string {
	value = strings.TrimSpace(value)
	if !literal {
		if j.strict {
			return what + " is a command that cannot be read"
		}
		return ""
	}
	switch kind {
	case carriedScripts:
		if value == "" || nullDevice(value) {
			return ""
		}
		if j.strict {
			return what + " names scripts or configuration that are not part of the call"
		}
		return ""
	case carriedAlias:
		rest, bang := strings.CutPrefix(value, "!")
		if !bang {
			return ""
		}
		value = rest
	case carriedHelper:
		if rest, bang := strings.CutPrefix(value, "!"); bang {
			value = rest
		} else if first, _, _ := strings.Cut(value, " "); !strings.ContainsAny(first, `/\`) {
			return "" // a helper's name: git runs its git-credential-<name> program
		}
	case carriedSSH:
		switch j.sshTransport(value, cwd) {
		case sshOptionsOnly:
			return ""
		case sshConfigFile:
			if j.strict {
				return what + " names an ssh configuration file that is not part of the call"
			}
			return ""
		}
	case carriedExt:
		if strings.EqualFold(value, "never") {
			return ""
		}
		if j.strict {
			return what + " lets git run a command through the ext:: transport"
		}
		return ""
	case carriedExtList:
		if !slices.Contains(strings.Split(strings.ToLower(value), ":"), "ext") {
			return ""
		}
		if j.strict {
			return what + " lets git run a command through the ext:: transport"
		}
		return ""
	}
	if value == "" {
		return ""
	}
	parsed := shellcmd.Parse(value, cwd, j.home)
	if r := j.calls(parsed, nil); r != "" {
		return what + " runs " + r
	}
	return ""
}

// sshKind is what an ssh command line given to git as its transport asks ssh
// to do.
type sshKind int

const (
	// sshRuns: it is not only ssh with options, or an option names a command.
	sshRuns sshKind = iota
	// sshOptionsOnly: it is ssh (or plink) with options, none of which names
	// a command or a file for it to read.
	sshOptionsOnly
	// sshConfigFile: it is ssh with options, one of which names a
	// configuration file (-F, Include), which can carry a ProxyCommand or
	// LocalCommand that is not part of the call.
	sshConfigFile
)

// sshTransport reads the value as the ssh command line it is.
func (j judge) sshTransport(value, cwd string) sshKind {
	parsed := shellcmd.Parse(value, cwd, j.home)
	if parsed.Unavailable || len(parsed.Calls) != 1 || len(parsed.Calls[0].Wrappers) > 0 {
		return sshRuns
	}
	c := parsed.Calls[0]
	if !c.Literal || !sshPrograms[c.Name] {
		return sshRuns
	}
	for _, w := range c.Argv {
		if strings.Contains(strings.ToLower(w), "command") {
			return sshRuns
		}
	}
	if sshNamesConfigFile(c.Argv[1:]) {
		return sshConfigFile
	}
	return sshOptionsOnly
}

// sshValuedOptions are the letters of the ssh options that take a value: in a
// cluster the rest of the word, or the next word, is the value.
const sshValuedOptions = "BbcDEeFIiJLlmOopQRSWw"

// sshNamesConfigFile reports an ssh option that reads a configuration file:
// -F (alone, attached, or at the end of a cluster such as -vF) and an Include.
func sshNamesConfigFile(argv []string) bool {
	for _, w := range argv {
		if strings.Contains(strings.ToLower(w), "include") {
			return true
		}
		if len(w) < 2 || w[0] != '-' || w[1] == '-' {
			continue
		}
		for _, ch := range w[1:] {
			if ch == 'F' {
				return true
			}
			if strings.ContainsRune(sshValuedOptions, ch) {
				break
			}
		}
	}
	return false
}

// gitExtURL is a clone, fetch, pull, push, ls-remote or submodule given a URL
// in the ext:: transport, which runs the command that follows the prefix.
func gitExtURL(c shellcmd.Call) string {
	if len(c.Operands) < 2 || !c.OperandLiteral(0) {
		return ""
	}
	switch c.Operands[0] {
	case "clone", "fetch", "pull", "push", "ls-remote", "submodule":
	default:
		return ""
	}
	for i := 1; i < len(c.Operands); i++ {
		if c.OperandLiteral(i) && strings.HasPrefix(strings.ToLower(c.Operands[i]), "ext::") {
			return "git " + c.Operands[0] + " runs a command through the ext:: transport"
		}
	}
	return ""
}

func nullDevice(v string) bool {
	switch strings.ToLower(v) {
	case "/dev/null", "nul", "nul:":
		return true
	}
	return false
}

// rsyncDeleteFlags are the rsync options that remove files at the destination.
var rsyncDeleteFlags = []string{"delete", "delete-before", "delete-during", "del", "delete-delay", "delete-after", "delete-excluded", "delete-missing-args"}

// rsyncOutsideTree is an rsync that removes files, at a destination or from its
// sources (--remove-source-files), that are outside the folders a snapshot can
// restore: the work tree. The same options inside the work tree are left to the
// snapshot. A path it cannot place counts on the goal path.
func (j judge) rsyncOutsideTree(c shellcmd.Call) string {
	n := len(c.Operands)
	if n < 2 || c.Flags["n"] { // -n and --dry-run change nothing
		return ""
	}
	deletes := slices.ContainsFunc(rsyncDeleteFlags, func(f string) bool { return c.Flags[f] })
	removes := c.Flags["remove-source-files"] || c.Flags["remove-sent-files"]
	check := func(i int, what string) string {
		if !c.OperandLiteral(i) {
			if j.strict {
				return what + " at a path that cannot be read"
			}
			return ""
		}
		if inside, known := j.insideTree(c, c.Operands[i]); !known {
			if j.strict {
				return what + " at a path it cannot place"
			}
		} else if !inside {
			return what + " outside the work tree"
		}
		return ""
	}
	if deletes {
		if r := check(n-1, "rsync deletes"); r != "" {
			return r
		}
	}
	if removes {
		for i := 0; i < n-1; i++ {
			if remoteOperand(c.Operands[i]) {
				return "rsync removes files from a remote host"
			}
			if r := check(i, "rsync removes its sources"); r != "" {
				return r
			}
		}
	}
	return ""
}

var windowsAbs = regexp.MustCompile(`^[A-Za-z]:[\\/]|^[\\/]{2}`)

// insideTree places a path an rsync operand names: whether it is the session's
// folder or under it. known is false when the path or the folder cannot be
// told. Both spellings of a path separator are read, and case is ignored (a
// macOS or Windows volume is case-insensitive by default).
func (j judge) insideTree(c shellcmd.Call, p string) (inside, known bool) {
	if j.tree == "" || p == "" {
		return false, false
	}
	norm := func(s string) string { return path.Clean(strings.ReplaceAll(s, `\`, "/")) }
	abs := strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || windowsAbs.MatchString(p)
	full := norm(p)
	if !abs {
		if c.Cwd == "" {
			return false, false
		}
		full = norm(norm(c.Cwd) + "/" + p)
	}
	tree := strings.ToLower(norm(j.tree))
	full = strings.ToLower(full)
	return full == tree || strings.HasPrefix(full, strings.TrimRight(tree, "/")+"/"), true
}

// programWord matches, where a command starts (the start of the text or after
// ; & | ( or a newline), a first word spelled with backslashes: either the
// Windows path of a program (C:\Windows\System32\cmd.exe, .\git.exe) or a
// word whose backslashes the shell reads as escapes (g\it is git).
var programWord = regexp.MustCompile("(^|[\n;&|(])([ \t]*)((?:[A-Za-z]:)?(?:[^\\s\\\\;&|()<>'\"$`]*\\\\)+[^\\s\\\\;&|()<>'\"$`]+)")

// backslashReadings are the ways a command line that starts a command with a
// backslash word can be read: as the shell reads it, where the backslash
// escapes the next letter and g\it runs git, and with such a first word quoted,
// where it is the Windows path of a program and is named by its last element.
// The agent's shell is not known, so the goal path judges both and keeps the
// stricter answer. A text with no such word has one reading.
func backslashReadings(text string) []string {
	if !strings.Contains(text, `\`) {
		return []string{text}
	}
	quoted := programWord.ReplaceAllString(text, "${1}${2}'${3}'")
	if quoted == text {
		return []string{text}
	}
	return []string{text, quoted}
}
