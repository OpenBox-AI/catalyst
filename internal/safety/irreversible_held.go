package safety

import (
	"cmp"
	"encoding/json"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// LocalEffects are what a held shell call does to files on this computer.
// The caller decides whether they can be undone, because only the caller
// knows what a snapshot or Git holds.
type LocalEffects struct {
	// Changes are the files that the call writes, moves or deletes.
	Changes []check.FileChange
	// Loss is the first part of the call that is not known to be harmless:
	// it can throw work away, send something or run code that is not shown.
	Loss string
}

// IrreversibilityHeld is IrreversibilityGoalPath for an action that a check
// has already held. It adds the changes to a database, which nothing on this
// computer can undo, and returns the local effects of a shell call.
//
// It is a question of its own because the goal check asks about actions that
// no check has held, and must not start to ask about more of them.
func IrreversibilityHeld(tool string, input json.RawMessage, cwd, home string) (string, bool, LocalEffects) {
	var held LocalEffects
	if _, _, server := check.SplitMCP(tool); server || strings.HasPrefix(tool, "mcp__") {
		// What the tool does is only what its server says.
		return "is a tool of a server, whose effects are not shown", true, held
	}
	if reason, bad := notShownReversible(tool, input, cwd, home, nil, &held); bad {
		return reason, true, held
	}
	if text, shell := goalShellText(tool, input); shell && text != nil {
		f := facts.Analyze(facts.Input{Command: *text, CWD: cwd, ActiveHome: home})
		if facts.SQLUnboundedChange(f) || facts.SQLSchemaDestroy(f) || len(facts.ExactSQLMutations(f)) > 0 {
			return destroyedRecords, true, held
		}
	}
	return "", false, held
}

// powerShellCalls reads only complete argument vectors. Quoted data stays
// data, and unread arguments cannot prove a publication or loss.
func powerShellCalls(tool string, input json.RawMessage, cwd, home string) []shellcmd.Call {
	command, ok := shellcmd.FromToolInput(input)
	if !ok || command == "" {
		return nil
	}
	parsed := facts.Analyze(facts.Input{Tool: tool, Command: command, Args: input, CWD: cwd, ActiveHome: home, DialectHint: facts.DialectPowerShell})
	var calls []shellcmd.Call
	for _, step := range parsed.Commands {
		if step.Kind == facts.CommandKindProcess && step.ArgvComplete && len(step.Argv) > 0 {
			calls = append(calls, shellcmd.LiteralCall(step.Argv, cwd, home))
		}
	}
	return calls
}

// PowerShellLosses lists the calls that publish and reports any known loss
// of work or records. Other effects remain unknown to this check.
func PowerShellLosses(tool string, input json.RawMessage, cwd, home string) (publications []shellcmd.Call, loss bool) {
	j := judge{home: home, tree: cwd, strict: true, held: &LocalEffects{}}
	for _, call := range powerShellCalls(tool, input, cwd, home) {
		reason := j.call(call)
		if Publishes(reason) {
			publications = append(publications, call)
		}
		loss = loss || LosesRecords(reason) || gitDiscards(call)
	}
	return publications, loss
}

// LosesRecords reports that the reason of IrreversibilityHeld is a known loss
// of database records. Every other reason is something that can happen.
func LosesRecords(reason string) bool { return reason == destroyedRecords }

const destroyedRecords = "deletes or overwrites database records"

// DiscardsWork reports a shell call that runs a Git command made to throw work
// away: `git reset --hard`, a forced clean, checkout or switch, a checkout or
// restore of the whole tree, and `git stash drop` or `clear`. What the work
// tree holds does not matter. A checkout or restore of named files and
// `git branch -D` are not on this list. It follows the programs that run
// another command, and reads only what the text shows: a command that cannot
// be read is not one of them.
func DiscardsWork(tool string, input json.RawMessage, cwd, home string) bool {
	if check.KindOf(tool) == check.KindPowerShell {
		return slices.ContainsFunc(powerShellCalls(tool, input, cwd, home), gitDiscards)
	}
	text, shell := goalShellText(tool, input)
	return shell && text != nil && scriptDiscards(backslashReadings(*text), cwd, home, 0)
}

// maxDiscardDepth bounds commands that run commands.
const maxDiscardDepth = 5

func scriptDiscards(readings []string, cwd, home string, depth int) bool {
	if depth > maxDiscardDepth {
		return false
	}
	for _, reading := range readings {
		for _, c := range shellcmd.Parse(reading, cwd, home).Calls {
			if gitDiscards(c) {
				return true
			}
			if script, ok := submoduleScript(c); ok && scriptDiscards([]string{script}, c.Cwd, home, depth+1) {
				return true
			}
			if n, ok := shellcmd.NestedCommand(c); ok && n.Readable {
				for _, script := range n.Scripts {
					inner := []string{script}
					if n.Dialect != shellcmd.DialectSh {
						inner = backslashReadings(script)
					}
					if scriptDiscards(inner, c.Cwd, home, depth+1) {
						return true
					}
				}
			}
		}
	}
	return false
}

// gitDiscards reads one call. Flags names a short option by its meaning for
// that subcommand, so -f counts only where it stands for --force.
func gitDiscards(c shellcmd.Call) bool {
	if c.Name != "git" || len(c.Operands) == 0 || !c.OperandLiteral(0) || c.Flags["help"] || c.Flags["h"] && !slices.Contains(c.Argv, "--h") {
		return false
	}
	has := func(name string) bool { return c.Flags[name] || startsLongOption(c.Argv, name) }
	switch c.Operands[0] {
	case "reset":
		return has("hard")
	case "clean":
		return !has("dry-run") && (has("force") || slices.ContainsFunc(c.FlagArgs["git:c"], cleansWithoutForce))
	case "checkout":
		return has("force") || namesWholeTree(c)
	case "switch":
		return has("force") || has("discard-changes")
	case "restore":
		// Without --worktree, --staged changes only the index.
		return (!has("staged") || has("worktree")) && namesWholeTree(c)
	case "stash":
		// After --, the word is a path to stash.
		return len(c.Operands) > 1 && (c.Operands[1] == "drop" || c.Operands[1] == "clear") && !c.Flags["--"]
	}
	return false
}

// startsLongOption reports the long option by its name or by the start of it,
// which Git takes when no other option starts the same way.
func startsLongOption(argv []string, name string) bool {
	for _, w := range argv {
		if w == "--" {
			return false
		}
		if start, long := strings.CutPrefix(w, "--"); long && strings.HasPrefix(name, start) {
			return true
		}
	}
	return false
}

// namesWholeTree reports a path of the call that covers the folder it runs in.
func namesWholeTree(c shellcmd.Call) bool {
	dir := filepath.ToSlash(c.Cwd)
	for i, word := range c.Operands {
		if i == 0 || word == "" || !c.OperandLiteral(i) {
			continue
		}
		p := strings.ReplaceAll(word, `\`, "/")
		if p == ":" {
			return true
		}
		for _, top := range []string{":/", ":(top)"} {
			p = strings.TrimPrefix(p, top)
		}
		p = path.Clean(p)
		// ".", "..", "/" and "../..", every name, or a folder above this one.
		if strings.Trim(p, "./") == "" || p == "*" || p == "**" || dir != "" && strings.HasPrefix(dir+"/", p+"/") {
			return true
		}
	}
	return false
}

// cleansWithoutForce reads a `-c` setting that makes every clean a forced one.
func cleansWithoutForce(setting string) bool {
	key, value, _ := strings.Cut(strings.ToLower(setting), "=")
	return key == "clean.requireforce" && slices.Contains([]string{"", "false", "no", "off", "0"}, value) && strings.Contains(setting, "=")
}

// submoduleScript is the command that `git submodule foreach` runs in each
// submodule. Its options belong to that command and not to git.
func submoduleScript(c shellcmd.Call) (string, bool) {
	if c.Name != "git" || len(c.Operands) < 2 || c.Operands[0] != "submodule" || c.Operands[1] != "foreach" {
		return "", false
	}
	words := c.Argv[slices.Index(c.Argv, "foreach")+1:]
	for len(words) > 0 && strings.HasPrefix(words[0], "-") {
		words = words[1:]
	}
	return strings.Join(words, " "), len(words) > 0
}

// add records what the call does to local files. Whatever the shared tables do
// not recognise counts as a loss.
func (l *LocalEffects) add(c shellcmd.Call) {
	changes, whole := shellcmd.WholeEffect(c)
	l.Changes = append(l.Changes, changes...)
	if !whole {
		l.lose(cmp.Or(c.Name, "the command") + " has effects that are not known to be harmless")
	}
}

func (l *LocalEffects) lose(reason string) {
	if l.Loss == "" {
		l.Loss = reason
	}
}

// assigns records the variables of a command. Only the ones that change how
// a program prints are known: any other can change what the calls run, where
// they connect or what they load.
func (l *LocalEffects) assigns(p shellcmd.Parsed) {
	if p.HomeEdits || p.UnreadAssign || slices.ContainsFunc(p.Assigned, func(name string) bool { return !shellcmd.DisplayVar(name) }) {
		l.lose("the command sets a variable that can change what runs")
	}
}

// databaseClients are the programs that can change a database, or send text
// to a server.
var databaseClients = []string{"psql", "mysql", "mariadb", "sqlcmd", "snowsql", "clickhouse-client", "clickhouse", "sqlite3", "duckdb", "bq", "mongosh", "mongo", "redis-cli",
	"cqlsh", "dropdb", "createdb", "dropuser", "mysqladmin", "pg_restore"}

// databaseChange reports every database client. A statement that seems to
// only read can call a function, and the client can send it to any server.
func databaseChange(c shellcmd.Call) string {
	if !slices.Contains(databaseClients, c.Name) {
		return ""
	}
	return c.Name + " can change a database"
}

// publishDryRuns are the dry-run flags of `<tool> publish` that the tool's own
// help documents. Another tool has none here, so its publish always counts.
var publishDryRuns = map[string][]string{"npm": {"--dry-run"}, "pnpm": {"--dry-run"}, "cargo": {"--dry-run", "-n"}}

// publishSwitches are options of these commands that take no value. After any
// other option without "=", the flag could be read as its value.
var publishSwitches = []string{"--json", "--provenance", "--ignore-scripts", "--no-git-checks", "--recursive", "-r", "--allow-dirty", "--no-verify", "--locked", "--offline"}

// publishesNothing reports a publish whose words prove that it is a dry run.
// The flag stands alone, exactly once and before any "--", no other word can
// turn it off, and nothing adds words that the text does not show.
func publishesNothing(c shellcmd.Call) bool {
	flags := publishDryRuns[c.Name]
	if flags == nil || !c.Literal || c.InputScript || slices.Contains(c.Wrappers, "xargs") || len(c.Argv) < 3 || c.Argv[1] != "publish" {
		return false
	}
	at := -1
	for i, word := range c.Argv {
		switch {
		case word == "--":
			return false
		case slices.Contains(flags, word):
			if at >= 0 {
				return false
			}
			at = i
		case strings.HasPrefix(word, "--d") || strings.HasPrefix(word, "--no-d"):
			// npm also takes the start of an option's name.
			return false
		}
	}
	if at < 0 {
		return false
	}
	if before := c.Argv[at-1]; strings.HasPrefix(before, "-") && !strings.Contains(before, "=") && !slices.Contains(publishSwitches, before) {
		return false
	}
	// npm reads a truth value after a switch as the value of the switch.
	return at+1 == len(c.Argv) || !slices.Contains([]string{"false", "true", "null", "0", "1"}, c.Argv[at+1])
}

var publication = regexp.MustCompile(`\bgit push\b|\b(?:npm|pnpm|yarn|bun|cargo|gem|twine|vsce|ovsx|docker|podman|helm|gh) \S+$|\bchanges a remote service$`)

// Publishes reports that the reason of one of the questions above is that
// something is published or deployed. It only names the effect: the answer
// to the question stays the same.
func Publishes(reason string) bool { return publication.MatchString(reason) }
