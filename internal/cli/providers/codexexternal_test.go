package providers

import (
	"database/sql"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	_ "modernc.org/sqlite"
)

func TestCodexExternalConversations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	db, err := sql.Open("sqlite", devconfig.SQLiteFileURI(filepath.Join(home, "state_5.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE threads(id TEXT PRIMARY KEY,thread_source TEXT,source TEXT,cwd TEXT,
		rollout_path TEXT,originator TEXT,attached_thread_parent_id TEXT,agent_path TEXT,agent_role TEXT,agent_nickname TEXT);
		CREATE TABLE thread_spawn_edges(child_thread_id TEXT PRIMARY KEY)`)
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{".git", "src", "nested/.git"} {
		if err := os.MkdirAll(filepath.Join(project, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]string{}
	rollout := func(id string) string {
		return filepath.Join(home, "sessions", "2026", "12", "24", "rollout-2026-12-24T11-22-33-"+id+".jsonl")
	}
	for _, id := range []string{"desktop", "terminal", "fork", "no-turn", "empty-turn", "exec", "agent", "scan", "child", "attached", "edge", "observer", "foreign", "empty", "wrong", "otherhome", "unlisted", "unknown"} {
		ids[id] = project
		exec(`INSERT INTO threads VALUES(?, 'user','vscode',?,?,'Codex Desktop',NULL,NULL,NULL,NULL)`, id, project, rollout(id))
	}
	delete(ids, "unlisted")
	exec(`UPDATE threads SET source='cli', originator='codex-tui',cwd=? WHERE id='terminal'`, filepath.Join(project, "src"))
	exec(`UPDATE threads SET rollout_path=? WHERE id='fork'`, rollout("fork_00000000-0000-0000-0000-000000000001"))
	exec(`UPDATE threads SET source='exec' WHERE id='exec';
		UPDATE threads SET thread_source='agent_created_thread' WHERE id='agent';
		UPDATE threads SET thread_source='security_scan' WHERE id='scan';
		UPDATE threads SET thread_source='subagent' WHERE id='child';
		UPDATE threads SET attached_thread_parent_id='desktop' WHERE id='attached';
		INSERT INTO thread_spawn_edges VALUES ('edge');
		UPDATE threads SET agent_role='worker' WHERE id='observer';
		UPDATE threads SET rollout_path='' WHERE id='empty';
		UPDATE threads SET originator=NULL WHERE id='unknown'`)
	exec(`UPDATE threads SET cwd=? WHERE id='foreign'`, filepath.Join(project, "nested"))
	exec(`UPDATE threads SET rollout_path=? WHERE id='wrong'`, rollout("desktop"))
	exec(`UPDATE threads SET rollout_path=? WHERE id='otherhome'`, filepath.Join(project, filepath.Base(rollout("otherhome"))))
	if got := CodexExternalConversations(ids); len(got) > 0 {
		t.Fatal("missing turn history", got)
	}
	history, err := sql.Open("sqlite", devconfig.SQLiteFileURI(filepath.Join(home, "thread_history_1.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer history.Close()
	if _, err = history.Exec(`CREATE TABLE thread_turns(thread_id TEXT,first_user_item_id TEXT)`); err != nil {
		t.Fatal(err)
	}
	for id := range ids {
		if id == "no-turn" {
			continue
		}
		item := "item"
		if id == "empty-turn" {
			item = ""
		}
		if _, err = history.Exec(`INSERT INTO thread_turns VALUES(?,?)`, id, item); err != nil {
			t.Fatal(err)
		}
	}
	if got := CodexExternalConversations(ids); !maps.Equal(got, map[string]bool{"desktop": true, "terminal": true, "fork": true, "attached": true}) {
		t.Fatalf("external conversations = %v", got)
	}
	exec(`DROP TABLE thread_spawn_edges`)
	if got := CodexExternalConversations(ids); len(got) != 0 {
		t.Fatalf("unsupported schema promoted %v", got)
	}
}
