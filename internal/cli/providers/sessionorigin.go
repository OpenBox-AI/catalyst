package providers

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"

	claudecode "github.com/openbox-ai/openbox-shift-left/internal/adapters/claude-code"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/codex"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/muse"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// SessionOriginEvidence returns a native child link or a background signal
// for the hook's own session. Unavailable or inconsistent input proves neither.
func SessionOriginEvidence(tool string, r trace.Record) (childID, parentID string, background bool) {
	if r.Stage != trace.StageHookIn || r.Provider != tool || r.SessionID == "" || r.Err != "" ||
		(r.Outcome != "" && r.Outcome != "ok") {
		return "", "", false
	}
	if r.EventType != "SubagentStart" && r.EventType != "SubagentStop" {
		return "", "", false
	}
	if tool == string(provider.Muse) && r.Detail["background_observer"] == true {
		return r.SessionID, "", true
	}
	if child, ok := r.Detail["subagent_id"].(string); ok && child != r.SessionID && strings.TrimSpace(child) != "" && (tool == string(provider.Codex) || tool == string(provider.ClaudeCode)) {
		return child, r.SessionID, false
	}
	// Older hook inputs have no separate origin fields.
	text, ok := r.Detail["stdin"].(string)
	if !ok {
		return "", "", false
	}
	switch provider.Name(tool) {
	case provider.ClaudeCode:
		var ev claudecode.HookEvent
		if json.Unmarshal([]byte(text), &ev) != nil || ev.SessionID != r.SessionID || ev.HookEventName != r.EventType {
			return "", "", false
		}
		childID = ev.AgentID
	case provider.Codex:
		var ev codex.HookEvent
		if json.Unmarshal([]byte(text), &ev) != nil || ev.SessionID != r.SessionID || ev.HookEventName != r.EventType {
			return "", "", false
		}
		childID = ev.AgentID
	case provider.Muse:
		var ev muse.HookEvent
		if json.Unmarshal([]byte(text), &ev) != nil || ev.SessionID != r.SessionID || ev.HookEventName != r.EventType {
			return "", "", false
		}
		return ev.RecordedSubagent()
	}
	if strings.TrimSpace(childID) == "" || childID == r.SessionID {
		return "", "", false
	}
	return childID, r.SessionID, false
}

// MuseSessionParent returns the parent saved by Muse's hook path, if known.
func MuseSessionParent(id string) string { return muse.RecordedParent(id) }

// CodexThreadOrigins covers children without a recorded SubagentStart. Query
// only origin metadata of already listed IDs. Unknown layouts fail open.
func CodexThreadOrigins(ids []string, visit func(id, source, parent string)) {
	query := `SELECT id,thread_source,CASE WHEN thread_source='subagent' AND length(source)<=16384 THEN source ELSE '' END FROM threads WHERE id`
	codexThreadRows("state_5.sqlite", ids, query, func(_ string, rows *sql.Rows) {
		for rows.Next() {
			var id, kind, raw string
			if rows.Scan(&id, &kind, &raw) != nil {
				continue
			}
			var source struct {
				Subagent struct {
					Spawn struct {
						Parent string `json:"parent_thread_id"`
					} `json:"thread_spawn"`
				} `json:"subagent"`
			}
			if kind == "subagent" && json.Unmarshal([]byte(raw), &source) != nil {
				continue
			}
			visit(id, kind, source.Subagent.Spawn.Parent)
		}
	})
}

// CodexExternalConversations matches only listed sessions to persisted,
// interactive threads in the same checkout. Codex also labels headless exec
// runs "user", and has_user_event can be zero even for interactive chats. A
// side chat a person opened beside another chat is a thread of its own.
// A missing column or unknown client cannot establish user initiation.
func CodexExternalConversations(ids map[string]string) map[string]bool {
	matched := map[string]bool{}
	var keys []string
	for id, project := range ids {
		if id != "" && strings.TrimSpace(id) == id && filepath.IsAbs(project) {
			keys = append(keys, id)
		}
	}
	const query = `SELECT id,cwd,rollout_path FROM threads
 WHERE thread_source='user' AND source IN ('cli','vscode')
 AND originator IN ('Codex Desktop','codex-tui')
 AND agent_path IS NULL AND agent_role IS NULL AND agent_nickname IS NULL
 AND NOT EXISTS (SELECT 1 FROM thread_spawn_edges WHERE child_thread_id=threads.id)
 AND length(cwd) BETWEEN 1 AND 32768 AND length(rollout_path) BETWEEN 1 AND 32768
 AND id`
	checkouts := map[string]string{}
	codexThreadRows("state_5.sqlite", keys, query, func(home string, rows *sql.Rows) {
		for rows.Next() {
			var id, cwd, rollout string
			if rows.Scan(&id, &cwd, &rollout) != nil || !codexRollout(home, rollout, id) {
				continue
			}
			project := ids[id]
			if project == "" {
				continue
			}
			if cwd != project {
				// Do not probe arbitrary filesystem paths from the native index.
				if rel, err := filepath.Rel(project, cwd); err != nil || !filepath.IsLocal(rel) {
					continue
				}
				root, ok := checkouts[cwd]
				if !ok {
					root, _ = sessionstate.CanonicalCheckout(cwd)
					checkouts[cwd] = root
				}
				if root != project {
					continue
				}
			}
			matched[id] = true
		}
	})
	// A client can create a thread before anyone sends a message. Require
	// a submitted turn on that same thread without selecting its contents.
	keys = keys[:0]
	for id := range matched {
		keys = append(keys, id)
	}
	confirmed := make(map[string]bool)
	const turns = `SELECT DISTINCT thread_id FROM thread_turns WHERE first_user_item_id IS NOT NULL AND first_user_item_id != '' AND thread_id`
	codexThreadRows("thread_history_1.sqlite", keys, turns, func(_ string, rows *sql.Rows) {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil && matched[id] {
				confirmed[id] = true
			}
		}
	})
	return confirmed
}

// Some native rollout names have a second UUID after the thread ID.
// Validate the index entry without opening or enumerating transcripts.
var codexRolloutSuffix = regexp.MustCompile(`_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func codexRollout(home, path, id string) bool {
	rel, err := filepath.Rel(home, path)
	if err != nil || !filepath.IsLocal(rel) || !strings.HasSuffix(path, ".jsonl") {
		return false
	}
	dir, _, _ := strings.Cut(rel, string(filepath.Separator))
	if dir != "sessions" && dir != "archived_sessions" {
		return false
	}
	name := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	name = codexRolloutSuffix.ReplaceAllString(name, "")
	stamp, ok := strings.CutPrefix(name, "rollout-")
	if !ok {
		return false
	}
	stamp, ok = strings.CutSuffix(stamp, "-"+id)
	if !ok {
		return false
	}
	_, err = time.Parse("2006-01-02T15-04-05", stamp)
	return err == nil
}

func codexThreadRows(store string, ids []string, query string, visit func(string, *sql.Rows)) {
	if len(ids) == 0 {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	root := devconfig.CodexHome(home, os.Getenv)
	path := filepath.Join(root, store)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || !filepath.IsAbs(path) {
		return
	}
	db, err := sql.Open("sqlite", devconfig.SQLiteFileURI(path)+"?mode=ro&_pragma=trusted_schema(OFF)&_pragma=query_only(ON)")
	if err != nil {
		return
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	for len(ids) > 0 {
		n := min(len(ids), 400)
		args := make([]any, n)
		for i, id := range ids[:n] {
			args[i] = id
		}
		ids = ids[n:]
		rows, err := db.QueryContext(ctx, query+` IN (?`+strings.Repeat(",?", n-1)+")", args...)
		if err != nil {
			return
		}
		visit(root, rows)
		rows.Close()
	}
}
