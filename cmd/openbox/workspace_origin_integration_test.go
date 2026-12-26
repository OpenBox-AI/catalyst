package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// Replay native payloads through the managed hook entrypoint and the actual
// list command. The same wording can be sent by a person or by the harness.
func TestWorkspaceOriginHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tc := range []struct{ provider, start, prompt string }{
		{"claude-code", "timeline-session-start.json", "timeline-user-prompt-submit.json"},
		{"codex", "sessionstart.json", "userpromptsubmit.json"},
		{"muse", "session-start-startup.json", "user-prompt-submit.json"},
	} {
		for _, capture := range []bool{false, true} {
			label := "private"
			if capture {
				label = "captured"
			}
			t.Run(tc.provider+"/"+label, func(t *testing.T) {
				root := t.TempDir()
				project := filepath.Join(root, "project")
				if err := os.MkdirAll(project, 0700); err != nil {
					t.Fatal(err)
				}
				if resolved, err := filepath.EvalSymlinks(project); err == nil {
					project = resolved
				}
				endpoint, requests := timelineIntegrationNoEgressServer(t)
				env, _ := timelineIntegrationEnv(t, root, capture, endpoint)
				env = append(env, "USERPROFILE="+filepath.Join(root, "user-home"), "APPDATA="+filepath.Join(root, "appdata"), "LOCALAPPDATA="+filepath.Join(root, "localappdata"), "OPENBOX_REALTIME=0", "OPENBOX_FINOPS=0")
				if tc.provider == "claude-code" {
					env = append(env, "CLAUDE_CODE_SESSION_ATTENDED=1")
				}
				const sid = "0195c7e4-1111-7000-8000-000000000001"
				for _, ev := range []timelineIntegrationEvent{{"SessionStart", tc.start}, {"UserPromptSubmit", tc.prompt}} {
					payload := timelineIntegrationPayload(t, filepath.Join("..", "..", "internal", "adapters", tc.provider, "testdata", ev.fixture), project, sid, func(v map[string]any) {
						if ev.hook == "UserPromptSubmit" {
							v["prompt"] = "Predict the single next message for this conversation."
						}
					})
					runTimelineIntegrationHook(t, bin, env, tc.provider, ev, payload)
				}
				run := func(args ...string) []byte {
					t.Helper()
					cmd := exec.Command(bin, args...)
					cmd.Env = env
					out, err := cmd.Output()
					if err != nil {
						t.Fatalf("%s: %v", args[1], err)
					}
					return out
				}
				list := func(view string) []sessionListEntry {
					t.Helper()
					var doc struct {
						Sessions []sessionListEntry `json:"sessions"`
						View     string             `json:"workspace_view"`
						Version  int                `json:"origin_version"`
					}
					out := run("session", "list", "--json", "--workspace-view", view, "--workspace-agent", tc.provider)
					if err := json.Unmarshal(out, &doc); err != nil || doc.View != view || doc.Version != 1 {
						t.Fatalf("invalid list response: %v %s", err, out)
					}
					return doc.Sessions
				}
				before := list("all")
				if len(before) != 1 || before[0].SessionID != sid {
					t.Fatalf("missing retained session: %+v", before)
				}
				if before[0].Origin != "unknown" || len(list("chats")) != 0 {
					t.Fatal("a prompt hook alone must not establish a user interaction")
				}
				// A native, checkout-bound conversation can be discovered after
				// the first listing, independently of any Catalyst launch.
				writeNativeConversation(t, root, project, tc.provider, sid)
				external := list("chats")
				if len(external) != 1 || external[0].SessionRef != before[0].SessionRef || external[0].Origin != "user" || external[0].OriginReason != "provider_user" {
					t.Fatalf("external conversation missing from Chats: %+v", list("all"))
				}
				if len(list("unconfirmed")) != 0 {
					t.Fatal("confirmed external chat remained unconfirmed")
				}
				run("session", "workspace-interaction", "--json", "--provider", tc.provider, "--session", sid, "--project", project, "--interaction", "launch")
				rows := list("chats")
				if len(rows) != 1 || rows[0].Origin != "user" || rows[0].OriginReason != "verified_launch" || rows[0].SessionRef != before[0].SessionRef {
					t.Fatalf("bound conversation lost: %+v", rows)
				}
				if len(list("unconfirmed")) != 0 || len(list("background")) != 0 {
					t.Fatal("bound chat classified twice")
				}
				if requests.Load() != 0 {
					t.Fatal("unexpected network request")
				}
			})
		}
	}
}

// Only disposable provider stores are used. These records mirror the native
// metadata read by the adapters, including paths outside the OpenBox store.
func writeNativeConversation(t *testing.T, root, project, tool, id string) {
	t.Helper()
	write := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	switch tool {
	case "claude-code":
		slug := regexp.MustCompile(`[^a-zA-Z0-9]`).ReplaceAllString(project, "-")
		row := fmt.Sprintf(`{"type":"user","entrypoint":"cli","userType":"external","isSidechain":false,"cwd":%q,"sessionId":%q,"turnOrigin":"human","origin":{"kind":"human"},"promptSource":"typed"}`, project, id)
		write(filepath.Join(root, "claude-home", "projects", slug, id+".jsonl"), row+"\n")
	case "muse":
		row := fmt.Sprintf(`{"project":%q,"session":%q}`, project, id)
		write(filepath.Join(root, "user-home", ".local", "share", "muse", "tui-history.jsonl"), "\"Example\"\n"+row+"\n")
	case "codex":
		home := filepath.Join(root, "codex-home")
		rollout := filepath.Join(home, "sessions", "2026", "12", "24", "rollout-2026-12-24T11-22-33-"+id+".jsonl")
		write(rollout, "{}\n")
		db, err := sql.Open("sqlite", devconfig.SQLiteFileURI(filepath.Join(home, "state_5.sqlite")))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err = db.Exec(`CREATE TABLE threads(id TEXT PRIMARY KEY,thread_source TEXT,source TEXT,cwd TEXT,rollout_path TEXT,originator TEXT,attached_thread_parent_id TEXT,agent_path TEXT,agent_role TEXT,agent_nickname TEXT);
 CREATE TABLE thread_spawn_edges(child_thread_id TEXT PRIMARY KEY)`); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`INSERT INTO threads VALUES (?,'user','vscode',?,?,'Codex Desktop',NULL,NULL,NULL,NULL)`, id, project, rollout); err != nil {
			t.Fatal(err)
		}
		history, err := sql.Open("sqlite", devconfig.SQLiteFileURI(filepath.Join(home, "thread_history_1.sqlite")))
		if err != nil {
			t.Fatal(err)
		}
		defer history.Close()
		if _, err = history.Exec(`CREATE TABLE thread_turns(thread_id TEXT,first_user_item_id TEXT)`); err != nil {
			t.Fatal(err)
		}
		if _, err = history.Exec(`INSERT INTO thread_turns VALUES(?,'item')`, id); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("no native conversation fixture", tool)
	}
}
