package safety

import (
	"cmp"
	"encoding/json"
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

// LosesRecords reports that the reason of IrreversibilityHeld is a known loss
// of database records. Every other reason is something that can happen.
func LosesRecords(reason string) bool { return reason == destroyedRecords }

const destroyedRecords = "deletes or overwrites database records"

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

var publication = regexp.MustCompile(`\bgit push\b|\b(?:npm|pnpm|yarn|bun|cargo|gem|twine|vsce|ovsx|docker|podman|helm|gh) \S+$|\bchanges a remote service$`)

// Publishes reports that the reason of one of the questions above is that
// something is published or deployed. It only names the effect: the answer
// to the question stays the same.
func Publishes(reason string) bool { return publication.MatchString(reason) }
