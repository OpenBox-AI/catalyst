package main

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestWorkspaceOriginScopedSends(t *testing.T) {
	isolateHome(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("OPENBOX_SPOOL_DIR", t.TempDir())
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		var list []sessionListEntry
		for _, id := range []string{"internal1", "internal2", "internal3", "internal4", "internal5", "pr", "untitled"} {
			list = append(list, sessionListEntry{Tool: tool, agentID: "profile", SessionID: id, SessionRef: "ref-" + id})
		}
		list[5].workspaceInteraction = "launch"
		annotateWorkspaceOrigins(nil, list)
		if chats := workspaceEntries(list, "chats", ""); len(chats) != 1 || chats[0].SessionID != "pr" {
			t.Fatalf("%s: expected only the PR conversation, got %v", tool, chats)
		}
		if got := len(workspaceEntries(list, "unconfirmed", "")); got != 6 {
			t.Fatalf("%s: expected six recoverable records, got %d", tool, got)
		}
		list[6].PendingQuestion = true
		if chats := workspaceEntries(list, "chats", ""); len(chats) != 2 || chats[1].SessionID != "untitled" {
			t.Fatalf("%s: untitled decision missing", tool)
		}
		for i, e := range list {
			want := "unknown"
			if i == 5 {
				want = "user"
			}
			if e.Origin != want || e.OriginReason == "" {
				t.Fatalf("%s %d: %+v", tool, i, e)
			}
			list[i].Goal.Text = "Predict a likely reply for this conversation."
		}
		list[6].workspaceInteraction = "adoption"
		list[6].Archived = true
		list[6].BackupID = "import"
		annotateWorkspaceOrigins(nil, list)
		for i, e := range list {
			if (e.Origin == "user") != (i >= 5) {
				t.Fatalf("%s %d: %+v", tool, i, e)
			}
		}
	}
}

func TestWorkspaceOriginCodexNative(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	db, err := sql.Open("sqlite", devconfig.SQLiteFileURI(filepath.Join(home, "state_5.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE threads(id TEXT PRIMARY KEY,thread_source TEXT,source TEXT);
	INSERT INTO threads VALUES ('chat','user','vscode'),('headless','user','exec'),('scan','security_scan','vscode'),
	('worker','subagent','{"subagent":{"thread_spawn":{"parent_thread_id":"chat"}}}'),
	('orphan','subagent','{"subagent":{"thread_spawn":{"parent_thread_id":"missing"}}}'),
	('malformed','subagent','{'),('backup','security_scan','vscode');`)
	if err != nil {
		t.Fatal(err)
	}
	var list []sessionListEntry
	for _, id := range []string{"chat", "headless", "scan", "worker", "orphan", "malformed", "backup"} {
		list = append(list, sessionListEntry{Tool: "codex", agentID: "profile", SessionID: id, SessionRef: "ref-" + id, Archived: id == "backup"})
	}
	list[0].workspaceInteraction = "launch"
	annotateWorkspaceOrigins(nil, list)
	for i, want := range []string{"user", "unknown", "background", "subagent", "subagent", "unknown", "unknown"} {
		if list[i].Origin != want {
			t.Errorf("%s: %+v", want, list[i])
		}
	}
	if list[3].ParentSessionRef != "ref-chat" || list[4].ParentSessionRef != "" {
		t.Fatal(list)
	}
	list[2].workspaceInteraction = "launch"
	list[3].workspaceInteraction = "adoption"
	annotateWorkspaceOrigins(nil, list)
	if list[2].OriginReason != "conflict" || list[3].Origin != "user" || list[3].ParentSessionRef != "ref-chat" {
		t.Fatal(list)
	}
}
