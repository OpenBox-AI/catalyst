package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestCodexSessionOrigins(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	db, err := sql.Open("sqlite", devconfig.SQLiteFileURI(filepath.Join(home, "state_5.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE threads(id TEXT PRIMARY KEY,thread_source TEXT,source TEXT);
 INSERT INTO threads VALUES ('main','user','vscode'), ('scan','security_scan','vscode'),
 ('child','subagent','{"subagent":{"thread_spawn":{"parent_thread_id":"main"}}}'),
 ('unknown',NULL,'vscode'),('broken','subagent','{'),('archived','security_scan','vscode');`)
	if err != nil {
		t.Fatal(err)
	}
	var list []sessionListEntry
	for _, id := range []string{"main", "scan", "child", "unknown", "broken", "archived"} {
		list = append(list, sessionListEntry{Tool: "codex", SessionID: id, SessionRef: "ref-" + id, Archived: id == "archived"})
	}
	annotateSessionOrigins(nil, list)
	for i, want := range []string{"user", "background", "subagent", "", "", ""} {
		if list[i].Origin != want {
			t.Errorf("%s origin %q want %q", list[i].SessionID, list[i].Origin, want)
		}
	}
	if list[2].ParentSessionRef != "ref-main" {
		t.Fatal(list[2])
	}
	list[2].Origin, list[2].ParentSessionRef = "", ""
	list = append(list, sessionListEntry{Tool: "codex", SessionID: "main", SessionRef: "another"})
	annotateSessionOrigins(nil, list)
	if list[2].ParentSessionRef != "" || list[2].Origin != "" {
		t.Fatal("ambiguous parent linked")
	}
}

func TestSessionOriginHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		for _, capture := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/capture-%t", tool, capture), func(t *testing.T) {
				t.Setenv("CODEX_HOME", t.TempDir())
				f := newObservedWorktreeFixture(t, bin, tool, capture)
				const child = "worker-session"
				// A lifecycle hook alone does not create an independent conversation.
				// Exercise the case where both histories already exist.
				scope := f.scope
				scope.SessionID = child
				if _, err := constraints.Update(scope, func(s *constraints.State) error { s.DesktopTurn = "child-turn"; return nil }); err != nil {
					t.Fatal(err)
				}
				fields := map[string]any{"agent_id": child, "agent_type": "worker"}
				if tool == "muse" {
					fields = map[string]any{"session_id": child, "child_session_id": child, "subagent_id": "skill-reminder"}
				}
				f.hookAs(t, "SubagentStart", "", "", fields)
				t.Setenv("OPENBOX_TRACE_DIR", f.traceDir)
				a, out, errb := testApp(map[string]string{"OPENBOX_TRACE_DIR": f.traceDir})
				if code := a.run([]string{"session", "list", "--json", "--all"}); code != exitOK {
					t.Fatal(errb)
				}
				var doc struct{ Sessions []sessionListEntry }
				if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
					t.Fatal(err)
				}
				var parent, worker sessionListEntry
				for _, e := range doc.Sessions {
					if e.SessionID == child {
						worker = e
					}
					if e.SessionID == f.scope.SessionID {
						parent = e
					}
				}
				if parent.SessionRef == "" || worker.SessionRef == "" || parent.Origin != "" {
					t.Fatalf("missing or misclassified sessions: %+v", doc.Sessions)
				}
				if tool == "muse" {
					if worker.Origin != "background" {
						t.Fatalf("observer: %+v", worker)
					}
				} else if worker.Origin != "subagent" || worker.ParentSessionRef != parent.SessionRef {
					t.Fatalf("child: %+v", worker)
				}
			})
		}
	}
}

func TestSessionListIncludesAncestorContextWithoutChangingMatches(t *testing.T) {
	entries := []sessionListEntry{
		{SessionID: "child", SessionRef: "c", ParentSessionRef: "p", Origin: "subagent", PendingQuestion: true},
		{SessionID: "parent", SessionRef: "p", ParentSessionRef: "g", Origin: "subagent"},
		{SessionID: "root", SessionRef: "g"},
	}
	doc := sessionListDocument(entries, "needs-you", "child", nil, false, pageReq{Number: 1})
	hits := doc["sessions"].([]sessionListEntry)
	parents, _ := doc["ancestors"].([]sessionListEntry)
	if len(hits) != 1 || hits[0].SessionRef != "c" || doc["page"].(pageInfo).Total != 1 || len(parents) != 2 || parents[0].SessionRef != "p" || parents[1].SessionRef != "g" {
		t.Fatalf("filtered page: %+v", doc)
	}
}
