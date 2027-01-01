// Package safety holds the small questions about a tool call that more than
// one part of OpenBox asks.
package safety

import (
	"encoding/json"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// IsIrreversible reports whether the call has an effect a snapshot of the work
// tree cannot undo: something leaves this machine (a push, a publish, a
// message sent, an upload, a remote or cloud command) or changes the machine
// outside the folders OpenBox can snapshot (a service, a launchd job, a system
// setting, anything run as the administrator).
//
// It answers only what the call's text proves. A shell command it cannot read,
// a file edit, and a tool whose effect is not in its input (an MCP tool: the
// server's annotations decide, and only the caller has them) are not reported
// as irreversible. A false answer therefore means "not shown to be", never "safe".
// A caller that has the MCP annotations asks IrreversibilityWith instead.
//
// tool and input are the call as the agent made it; cwd is the directory it
// runs in and home the developer's home directory, which the shell parser uses
// to resolve paths.
func IsIrreversible(tool string, input json.RawMessage, cwd, home string) bool {
	_, bad := Irreversibility(tool, input, cwd, home)
	return bad
}

// Irreversibility is IsIrreversible with the first reason it found, in words
// a message can use ("git push", "curl sends data"). The reason is "" when the
// call is not shown to be irreversible.
func Irreversibility(tool string, input json.RawMessage, cwd, home string) (string, bool) {
	if check.KindOf(tool) != check.KindShell {
		return "", false
	}
	cmd, ok := shellcmd.FromToolInput(input)
	if !ok {
		return "", false
	}
	parsed := shellcmd.Parse(cmd, cwd, home)
	if r := (judge{home: home, tree: cwd}).calls(parsed, nil); r != "" {
		return r, true
	}
	return "", false
}

// HintLookup is what the caller knows of an MCP tool's annotations: the hints
// in its latest definition, and false when no definition with an annotations
// object was seen (the inventory's ToolHints answers exactly this).
type HintLookup func(server, tool string) (inventory.Hints, bool)

// IrreversibilityWith is Irreversibility for a caller that can look up MCP
// tool annotations. A shell call is answered exactly as Irreversibility
// answers it. An MCP call (mcp__<server>__<tool>) is irreversible unless its
// annotations are recorded and say it neither is destructive nor reaches an
// open world: a tool with no recorded annotations, a lookup that cannot be
// made (hints nil) and a name that has no server to look under all count as
// irreversible, because nothing shows the effect can be undone. Every other
// tool is answered as Irreversibility answers it.
func IrreversibilityWith(tool string, input json.RawMessage, cwd, home string, hints HintLookup) (string, bool) {
	if !strings.HasPrefix(tool, "mcp__") {
		return Irreversibility(tool, input, cwd, home)
	}
	server, name, ok := check.SplitMCP(tool)
	if !ok {
		return tool + " is an MCP tool with no server to read its annotations from", true
	}
	var h inventory.Hints
	known := false
	if hints != nil {
		h, known = hints(server, name)
	}
	switch {
	case !known:
		return tool + " has no recorded annotations", true
	case h.Destructive:
		return tool + " is declared destructive", true
	case h.OpenWorld:
		return tool + " is declared to reach beyond this machine", true
	}
	return "", false
}

// museShellInput is Muse's tool that types into a shell that is already
// running: its text is a shell command line the shell executes.
const museShellInput = "bash_input"

// IrreversibilityGoalPath is the question the goal check asks of the call in
// hand: may the agent carry on, or must the developer be asked? There a call
// that is not shown reversible counts as irreversible, the rule
// IrreversibilityWith applies to an MCP tool. For a shell call that adds, to
// what Irreversibility finds, a command that cannot be read (a parse failure,
// an eval or a command line built by a substitution, a script handed to
// `sh -c` that is not literal), a command whose name is not literal, and a
// script the shell sources, whose content is not in the call. It also adds a
// program that runs another command the parser cannot read (cmd /c with a
// variable, pwsh -EncodedCommand, a wrapper that takes an option it does not
// know), a command a git config value, a variable or a git option carries that
// cannot be read, a git subcommand that is not literal, and an rsync that
// deletes at a destination it cannot place, a shell script xargs builds from
// its input, and the ext:: transport and an ssh configuration file a git call
// names. A plainly parsed
// command none of whose calls is irreversible stays reversible. Every other
// tool is answered as IrreversibilityWith answers it.
//
// The snapshot gate keeps asking Irreversibility, which answers false for what
// it cannot read: it runs only after a discard rule has already hit, and an
// unreadable call is not a reason to snapshot.
func IrreversibilityGoalPath(tool string, input json.RawMessage, cwd, home string, hints HintLookup) (string, bool) {
	return notShownReversible(tool, input, cwd, home, hints, nil)
}

// notShownReversible is IrreversibilityGoalPath. With held set it also reads
// the databases that the call changes, and collects the call's local effects.
func notShownReversible(tool string, input json.RawMessage, cwd, home string, hints HintLookup, held *LocalEffects) (string, bool) {
	text, shell := goalShellText(tool, input)
	if !shell {
		return IrreversibilityWith(tool, input, cwd, home, hints)
	}
	if text == nil {
		return "a shell command that cannot be read", true
	}
	j := judge{home: home, tree: cwd, strict: true, held: held}
	for _, reading := range backslashReadings(*text) {
		if r := j.calls(shellcmd.Parse(reading, cwd, home), nil); r != "" {
			return r, true
		}
	}
	return "", false
}

// goalShellText is the command line of a shell call: shell is false for a
// tool that is not a shell, and text is nil when a shell tool's input carries
// no command it can read. Muse's bash_input is a shell call only when its
// input carries a command string.
func goalShellText(tool string, input json.RawMessage) (text *string, shell bool) {
	if tool == museShellInput {
		if t, ok := TypedShellText(tool, input); ok {
			return &t, true
		}
		return nil, false
	}
	if check.KindOf(tool) != check.KindShell {
		return nil, false
	}
	if cmd, ok := shellcmd.FromToolInput(input); ok {
		return &cmd, true
	}
	return nil, true
}

// TypedShellText is the command line Muse's bash_input types into the shell
// that is already running: its "command" (or "cmd") string, or the "input"
// text the tool is documented with. ok is false for any other tool and for a
// bash_input whose input carries no such string.
func TypedShellText(tool string, input json.RawMessage) (string, bool) {
	if tool != museShellInput {
		return "", false
	}
	if cmd, ok := shellcmd.FromToolInput(input); ok {
		return cmd, true
	}
	var typed struct {
		Input string `json:"input"`
	}
	if err := json.Unmarshal(input, &typed); err != nil || typed.Input == "" {
		return "", false
	}
	return typed.Input, true
}

// ReachesOutside reports one call that is known to act beyond the project's
// files, such as a publication, a deployment, a message or a system change. A
// call it does not know, such as a script, is not reported.
func ReachesOutside(c shellcmd.Call, cwd, home string) bool {
	return judge{home: home, tree: cwd}.call(c) != ""
}

func (j judge) call(c shellcmd.Call) string {
	if !c.NameLiteral() {
		return ""
	}
	for _, w := range c.Wrappers {
		if w == "sudo" || w == "doas" {
			return "runs as the administrator"
		}
	}
	if j.held != nil {
		if r := databaseChange(c); r != "" {
			return r
		}
		j.held.add(c)
	}
	if n, ok := shellcmd.NestedCommand(c); ok {
		if r := j.nested(c, n); r != "" {
			return r
		}
	}
	first := ""
	if len(c.Operands) > 0 {
		first = c.Operands[0]
	}
	switch c.Name {
	case "git":
		if j.strict && len(c.Operands) > 0 && !c.OperandLiteral(0) {
			return "git runs a subcommand that cannot be read"
		}
		if r := j.git(c, gitAliasesOf(c), 0); r != "" {
			return r
		}
		return j.gitCarriedCommand(c)
	case "npm", "pnpm", "yarn", "bun", "cargo", "gem", "twine", "vsce", "ovsx", "docker", "podman", "helm":
		if verbIn(c.Operands, publishVerbs[c.Name]) && !(j.held != nil && publishesNothing(c)) {
			return c.Name + " " + first
		}
	case "gh":
		if verbIn(c.Operands, ghWrites) || ghAPIWrite(c) {
			return "gh " + first
		}
	case "mail", "mailx", "sendmail", "mutt", "msmtp", "swaks", "ssmtp":
		return c.Name + " sends a message"
	case "curl":
		if curlSends(c) {
			return "curl sends data"
		}
	case "wget":
		if c.Flags["post-data"] || c.Flags["post-file"] || c.Flags["method"] || c.Flags["body-data"] || c.Flags["body-file"] {
			return "wget sends data"
		}
	case "scp", "rsync":
		// The last operand is where the files go.
		if n := len(c.Operands); n > 1 && remoteOperand(c.Operands[n-1]) {
			return c.Name + " to a remote host"
		}
		if c.Name == "rsync" {
			return j.rsyncOutsideTree(c)
		}
	case "ssh", "sftp", "ftp", "telnet", "nc", "ncat", "netcat", "socat", "sshpass":
		return c.Name + " reaches a remote host"
	case "launchctl", "systemctl", "service", "networksetup", "scutil", "pmset", "diskutil", "crontab", "at", "schtasks", "sc", "reg", "netsh", "mkfs", "fdisk", "csrutil", "spctl", "tccutil", "dscl", "sysadminctl":
		if !readOnlySystem(c) {
			return c.Name + " changes the system"
		}
	case "defaults":
		if verbIn(c.Operands, map[string]bool{"write": true, "delete": true, "import": true, "rename": true}) {
			return "defaults changes a setting"
		}
	case "kubectl", "oc", "terraform", "tofu", "pulumi", "aws", "gcloud", "az", "doctl", "flyctl", "fly", "heroku", "vercel", "netlify", "wrangler", "firebase", "railway", "supabase":
		if !verbIn(c.Operands, readVerbs) {
			return c.Name + " changes a remote service"
		}
	}
	return ""
}

// gitAlias is one `-c alias.<name>=<expansion>` (or --config-env) on the
// command line. known is false for --config-env, whose value is the name of an
// environment variable, so the expansion is not in the command's text.
type gitAlias struct {
	expansion string
	known     bool
}

// maxAliasDepth bounds alias-of-alias expansion.
const maxAliasDepth = 5

// gitAliasesOf is the aliases the command line itself defines, by lowercased
// name (git lowercases a config variable's name); a later definition wins.
func gitAliasesOf(c shellcmd.Call) map[string]gitAlias {
	var out map[string]gitAlias
	add := func(kv string, known bool) {
		key, val, hasVal := strings.Cut(kv, "=")
		name, isAlias := cutFoldPrefix(key, "alias.")
		if !isAlias || name == "" || !hasVal {
			return
		}
		if out == nil {
			out = map[string]gitAlias{}
		}
		out[strings.ToLower(name)] = gitAlias{expansion: val, known: known}
	}
	for _, kv := range c.FlagArgs["git:c"] {
		add(kv, true)
	}
	for _, kv := range c.FlagArgs["git:config-env"] {
		add(kv, false)
	}
	return out
}

func cutFoldPrefix(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return "", false
	}
	return s[len(prefix):], true
}

// irreversibleGit reads one git call: a push, a subcommand that is an alias
// (defined on the command line, or one that could be in the developer's git
// config), and `submodule foreach`, which runs a nested command.
func (j judge) git(c shellcmd.Call, aliases map[string]gitAlias, depth int) string {
	if len(c.Operands) == 0 || !c.OperandLiteral(0) {
		return ""
	}
	sub := c.Operands[0]
	switch {
	case sub == "push":
		if !c.Flags["dry-run"] && !c.Flags["n"] {
			return "git push"
		}
		return ""
	case sub == "submodule":
		return j.submoduleForeach(c)
	case gitBuiltins[sub]:
		return "" // git ignores an alias that shadows one of its own commands
	}
	a, defined := aliases[sub]
	if !defined {
		return "git " + sub + " is not a git command, so it may be an alias"
	}
	if !a.known || depth >= maxAliasDepth {
		return "git alias " + sub + " has an expansion that cannot be read"
	}
	return j.aliasExpansion(c, sub, a.expansion, aliases, depth)
}

func (j judge) aliasExpansion(c shellcmd.Call, name, expansion string, aliases map[string]gitAlias, depth int) string {
	expansion = strings.TrimSpace(expansion)
	unread := "git alias " + name + " has an expansion that cannot be read"
	if expansion == "" {
		return unread
	}
	if rest, shell := strings.CutPrefix(expansion, "!"); shell {
		if r := j.nestedScript(rest, c.Cwd); r != "" {
			return "git alias " + name + " runs " + r
		}
		return ""
	}
	parsed := shellcmd.Parse("git "+expansion, c.Cwd, j.home)
	if parsed.Unavailable || len(parsed.Calls) != 1 {
		return unread
	}
	inner := parsed.Calls[0]
	if inner.Name != "git" || len(inner.Operands) == 0 {
		return unread
	}
	if r := j.git(inner, aliases, depth+1); r != "" {
		return "git alias " + name + " runs " + r
	}
	return ""
}

// irreversibleSubmoduleForeach is `git submodule foreach <command>`: the
// command runs in every submodule, so it is irreversible unless it is read and
// shown reversible. Other submodule subcommands are not affected.
func (j judge) submoduleForeach(c shellcmd.Call) string {
	if len(c.Operands) < 2 || c.Operands[1] != "foreach" || len(c.Operands) == 2 {
		return ""
	}
	for i := 2; i < len(c.Operands); i++ {
		if !c.OperandLiteral(i) {
			return "git submodule foreach runs a command that cannot be read"
		}
	}
	if r := j.nestedScript(strings.Join(c.Operands[2:], " "), c.Cwd); r != "" {
		return "git submodule foreach runs " + r
	}
	return ""
}

// nestedScript is the first reason a shell command string a git alias or
// `submodule foreach` runs is irreversible. A string the parser cannot read, or
// a call whose command name is not literal, is irreversible: it is not shown
// to be anything else.
func (j judge) nestedScript(script, cwd string) string {
	parsed := shellcmd.Parse(script, cwd, j.home)
	if parsed.Unavailable {
		return "a command that cannot be read"
	}
	for _, n := range parsed.Calls {
		if !n.NameLiteral() {
			return "a command that cannot be read"
		}
		if r := j.call(n); r != "" {
			return r
		}
	}
	return ""
}

// gitBuiltins are the commands git ships (porcelain, plumbing and helpers), the
// ones a subcommand is read against before it could be an alias. A command that
// reaches another system by design (send-email, imap-send, svn, p4, cvs*,
// send-pack, http-push, subtree, daemon, instaweb) is left out on purpose: it is
// not shown reversible.
var gitBuiltins = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(`add am annotate apply archive bisect blame branch bugreport bundle
		cat-file check-attr check-ignore check-mailmap check-ref-format checkout checkout-index cherry cherry-pick
		citool clean clone column commit commit-graph commit-tree config count-objects credential credential-cache
		credential-store describe diagnose diff diff-files diff-index diff-tree difftool fast-export fast-import
		fetch fetch-pack filter-branch fmt-merge-msg for-each-ref for-each-repo format-patch fsck gc get-tar-commit-id
		gitk grep gui hash-object help hook http-fetch index-pack init interpret-trailers log ls-files ls-remote
		ls-tree mailinfo mailsplit maintenance merge merge-base merge-file merge-index merge-one-file merge-tree
		mergetool mktag mktree multi-pack-index mv name-rev notes pack-objects pack-redundant pack-refs patch-id
		prune prune-packed pull range-diff read-tree rebase receive-pack reflog refs remote repack replace replay
		repo request-pull rerere reset restore rev-list rev-parse revert rm scalar shortlog show show-branch
		show-index show-ref sparse-checkout stage stash status stripspace switch symbolic-ref tag unpack-file
		unpack-objects update-index update-ref update-server-info upload-archive upload-pack var verify-commit
		verify-pack verify-tag version whatchanged worktree write-tree backfill survey history last-modified
		init-db fsck-objects credential-netrc credential-osxkeychain merge-octopus merge-ours merge-recursive
		merge-recursive-ours merge-recursive-theirs merge-resolve merge-subtree quiltimport`) {
		m[n] = true
	}
	return m
}()

var publishVerbs = map[string]map[string]bool{
	"npm":    {"publish": true, "unpublish": true, "deprecate": true, "dist-tag": true, "owner": true, "access": true},
	"pnpm":   {"publish": true},
	"yarn":   {"publish": true, "npm": true},
	"bun":    {"publish": true},
	"cargo":  {"publish": true, "yank": true, "owner": true},
	"gem":    {"push": true, "yank": true},
	"twine":  {"upload": true},
	"vsce":   {"publish": true},
	"ovsx":   {"publish": true},
	"docker": {"push": true},
	"podman": {"push": true},
	"helm":   {"push": true, "install": true, "upgrade": true, "uninstall": true, "rollback": true},
}

// ghWrites are the gh subcommands that change something on GitHub.
var ghWrites = map[string]bool{"create": true, "merge": true, "close": true, "comment": true, "review": true, "delete": true, "edit": true,
	"fork": true, "rename": true, "transfer": true, "archive": true, "upload": true, "reopen": true, "ready": true, "lock": true, "unlock": true}

// readVerbs name a read of a remote service: a command that has one is not
// shown to change anything.
var readVerbs = map[string]bool{"get": true, "list": true, "ls": true, "describe": true, "show": true, "status": true, "whoami": true,
	"version": true, "help": true, "plan": true, "info": true, "view": true, "logs": true, "top": true, "diff": true, "validate": true,
	"fmt": true, "init": true, "config": true, "context": true, "contexts": true, "login": true, "auth": true, "explain": true, "events": true,
	"cluster-info": true, "api-resources": true, "api-versions": true, "current-context": true, "output": true}

func verbIn(operands []string, set map[string]bool) bool {
	for _, o := range operands {
		if set[o] {
			return true
		}
	}
	return false
}

// ghAPIWrite is `gh api` with a method other than GET, or with fields (which
// make it a POST).
func ghAPIWrite(c shellcmd.Call) bool {
	if len(c.Operands) == 0 || c.Operands[0] != "api" {
		return false
	}
	for k := range c.Flags {
		switch k {
		case "-f", "-F", "f", "F", "--field", "--raw-field", "field", "raw-field", "--input", "input":
			return true
		}
	}
	for i, a := range c.Argv {
		if a == "-X" || a == "--method" {
			if i+1 < len(c.Argv) && strings.ToUpper(c.Argv[i+1]) != "GET" && strings.ToUpper(c.Argv[i+1]) != "HEAD" {
				return true
			}
		}
	}
	return false
}

// curlSends is a curl that sends a body or uses a method that changes the
// remote side.
func curlSends(c shellcmd.Call) bool {
	for _, m := range c.FlagArgs["request"] {
		switch strings.ToUpper(m) {
		case "GET", "HEAD", "OPTIONS":
		default:
			return true
		}
	}
	for k := range c.Flags {
		k = strings.TrimLeft(k, "-")
		if k == "data" || k == "form" || k == "upload-file" || k == "d" || k == "F" || k == "T" || k == "json" ||
			strings.HasPrefix(k, "data-") || strings.HasPrefix(k, "form-") {
			return true
		}
	}
	return false
}

// remoteOperand is a scp or rsync operand of the form host:path or
// user@host:path, as opposed to a local path, a URL or a Windows drive.
func remoteOperand(op string) bool {
	if strings.Contains(op, "://") {
		return true
	}
	i := strings.IndexByte(op, ':')
	if i <= 1 { // no colon, or a one-letter Windows drive
		return false
	}
	return !strings.ContainsAny(op[:i], "/\\")
}

// readOnlySystem is a system command that only reads.
func readOnlySystem(c shellcmd.Call) bool {
	switch c.Name {
	case "crontab":
		return c.Flags["-l"]
	case "launchctl":
		return verbIn(c.Operands, map[string]bool{"list": true, "print": true, "print-disabled": true, "blame": true, "help": true, "version": true, "managerpid": true, "manageruid": true, "dumpstate": true})
	case "systemctl":
		return verbIn(c.Operands, map[string]bool{"status": true, "show": true, "list-units": true, "list-unit-files": true, "is-active": true, "is-enabled": true,
			"is-failed": true, "cat": true, "list-timers": true, "list-sockets": true, "list-dependencies": true, "help": true})
	case "networksetup", "scutil", "pmset", "diskutil", "csrutil", "spctl", "dscl", "sysadminctl", "tccutil":
		for _, o := range c.Operands {
			for _, p := range []string{"-get", "--get", "-list", "-print", "-show", "-read", "-info"} {
				if strings.HasPrefix(o, p) {
					return true
				}
			}
			if verbIn([]string{o}, map[string]bool{"list": true, "get": true, "show": true, "status": true, "info": true, "read": true, "print": true, "activity": true}) {
				return true
			}
			break
		}
		for f := range c.Flags {
			if f == "-g" || f == "--dns" || f == "--proxy" || f == "--nwi" || f == "--get" {
				return true
			}
			for _, p := range []string{"-get", "--get", "-list", "-print", "-show", "-read", "-info"} {
				if strings.HasPrefix(f, p) {
					return true
				}
			}
		}
		return false
	case "service":
		return verbIn(c.Operands, map[string]bool{"status": true, "--status-all": true})
	case "sc", "reg", "schtasks", "netsh":
		return verbIn(c.Operands, map[string]bool{"query": true, "queryex": true, "qc": true, "/query": true, "show": true, "export": true})
	}
	return false
}
