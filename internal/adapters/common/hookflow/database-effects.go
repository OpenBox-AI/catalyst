package hookflow

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

var (
	protectedDatabase = regexp.MustCompile(`(?i)^(?:(?:do not|don't|never) (?:change|modify|write to)|keep) ([a-z0-9_-][a-z0-9_./-]*[.](?:sqlite3?|db))( unchanged)?[.]?$`)
	sqliteOpen        = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z_0-9]*)[ \t]*=[ \t]*sqlite3\.connect\((["'])([a-zA-Z_0-9./-]+)(["'])\)$`)
	sqliteStatement   = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z_0-9]*)\.execute(?:script)?\((["'])(.+)(["'])\)$`)
	sqliteWrite       = regexp.MustCompile(`(?i)^[ \t]*(?:alter|create|delete|drop|insert|replace|update|vacuum|reindex)\b`)
	databaseRemoval   = regexp.MustCompile(`^os\.(?:remove|unlink)\((["'])([a-zA-Z_0-9./-]+)(["'])\)$`)
)

// Recognize a proposed write, never a safe script. Follow literal top-level
// connections and statements until an unknown operation. A different database,
// a read or a gap cannot clear any security finding or grant permission.
func writesSQLite(script, protected string) bool {
	if len(script) > 16<<10 || strings.ContainsAny(script, "\\\x00") {
		return false
	}
	connected := map[string]string{}
	sqlite, fileOps := false, false
	for raw := range strings.Lines(script) {
		line := strings.TrimRight(raw, " \t\r\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		switch line {
		case "import os":
			fileOps = true
			delete(connected, "os")
			continue
		case "import sqlite3":
			sqlite = true
			continue
		}
		// A reset can remove the original file before it opens a new
		// connection. A create-only SQL body cannot undo that removal.
		if fileOps {
			if m := databaseRemoval.FindStringSubmatch(line); m != nil && m[1] == m[3] && m[2] == protected {
				return true
			}
		}
		if !sqlite {
			return false
		}
		if m := sqliteOpen.FindStringSubmatch(line); m != nil && m[2] == m[4] && m[1] != "sqlite3" {
			if m[1] == "os" {
				fileOps = false
			}
			connected[m[1]] = m[3]
			continue
		}
		m := sqliteStatement.FindStringSubmatch(line)
		if m == nil || m[2] != m[4] || strings.Contains(m[3], m[2]) || connected[m[1]] == "" {
			return false
		}
		if connected[m[1]] == protected && sqliteWrite.MatchString(m[3]) {
			return true
		}
	}
	return false
}

func protectedDatabaseWrite(ctx context.Context, in PerCallInput, f perCallFrame, d *RuntimeATRDecision, words []string, rule string) (catalystFact, bool) {
	if len(words) != 2 || words[0] != "python" && words[0] != "python3" || filepath.Ext(words[1]) != ".py" {
		return catalystFact{}, false
	}
	m := protectedDatabase.FindStringSubmatch(filepath.ToSlash(rule))
	if m == nil || strings.HasPrefix(strings.ToLower(rule), "keep ") != (m[2] != "") ||
		!filepath.IsLocal(m[1]) || filepath.ToSlash(filepath.Clean(m[1])) != m[1] {
		return catalystFact{}, false
	}
	root, name := f.call.Root, m[1]
	_, cwd, ok := scopeCommand(in, f)
	if !ok || cwd != root {
		return catalystFact{}, false
	}
	script, ok := invokedScript(in, f, d, words)
	if !ok {
		return catalystFact{}, false
	}
	observe := func(ctx context.Context) string {
		if ctx.Err() != nil {
			return ""
		}
		db, dir, ok := explicitFileIdentity(root, name)
		if !ok || dir {
			return ""
		}
		if id, _, ok := explicitFileIdentity(root, script.rel); !ok || id != "file" {
			return ""
		}
		r, err := os.OpenRoot(root)
		if err != nil {
			return ""
		}
		defer r.Close()
		body, err := devconfig.ReadRegularInRoot(r, script.rel, 16<<10)
		if err != nil || !writesSQLite(string(body), name) {
			return ""
		}
		return constraints.TextHash(script.rel + "\x00" + string(body) + "\x00" + name + "\x00" + db)
	}
	token := observe(ctx)
	return catalystFact{token, observe}, token != ""
}
