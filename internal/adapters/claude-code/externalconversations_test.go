package claudecode

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExternalConversations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	project, slug := "/work/app.v2", "-work-app-v2"
	if os.PathSeparator == '\\' {
		project, slug = `C:\work\app.v2`, "C--work-app-v2"
	}
	dir := filepath.Join(home, "projects", slug)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const id = "e624c61d-bf65-4032-b7ce-f2ffc7f0f764"
	path := filepath.Join(dir, id+".jsonl")
	human := fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":%q,"entrypoint":"cli","userType":"external","isSidechain":false,"turnOrigin":"human","origin":{"kind":"human"},"promptSource":"typed"}`, id, project) + "\n"
	desktop := strings.NewReplacer(`"cli"`, `"claude-desktop"`, `"typed"`, `"sdk"`).Replace(human)
	synthetic := strings.Replace(desktop, `"turnOrigin":"human"`, `"turnOrigin":"host_synthetic"`, 1)
	foreign := strings.Replace(human, id, "d77f6edb-4216-4bc9-96da-c631048ba3ae", 1)
	for _, tc := range []struct {
		name, data string
		want       bool
	}{
		{"interactive", human, true},
		{"desktop", desktop, true},
		{"synthetic", synthetic, false},
		{"sdk", strings.Replace(desktop, "claude-desktop", "sdk-cli", 1), false},
		{"missing origin", strings.Replace(human, `"kind":"human"`, "", 1), false},
		{"sidechain", strings.Replace(human, "false", "true", 1), false},
		{"meta", strings.Replace(human, `"type"`, `"isMeta":true,"type"`, 1), false},
		{"child", strings.Replace(human, `"type"`, `"agentId":"child","type"`, 1), false},
		{"another folder", strings.Replace(human, "app.v2", "app-v2", 1), true},
		{"editor", strings.Replace(human, `"cli"`, `"claude-vscode"`, 1), true},
		{"inherited", foreign, false},
		{"resumed", synthetic + strings.Repeat("{}\n", 50000) + human, true},
		{"late first message", strings.Repeat("{}\n", 50000) + human + strings.Repeat("{}\n", 50000), true},
		{"after a long row", `{"image":"` + strings.Repeat("a", 1<<20) + "\"}\n" + human, true},
		{"fork", foreign + human, true},
		{"nested prompt metadata", `{"type":"user","message":` + strings.TrimSpace(human) + "}\n", false},
		{"partial", strings.TrimSuffix(human, "}\n"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			got := ExternalConversations(map[string]string{id: project, "../" + id: project})
			if got[id] != tc.want || (!tc.want && len(got) != 0) || len(got) > 1 {
				t.Fatalf("got %v, want match %t", got, tc.want)
			}
		})
	}
	// A linked worktree has a folder of its own, not the recorded checkout's.
	worktree := filepath.Join(home, "projects", slug+"--claude-worktrees-one")
	if err := os.MkdirAll(worktree, 0700); err != nil {
		t.Fatal(err)
	}
	// A copied folder must not hide the chat, whichever copy is a stub.
	copied := filepath.Join(worktree, id+".jsonl")
	for _, tc := range []struct {
		first, second string
		want          bool
	}{{human, "{}\n", true}, {"{}\n", human, true}, {human, human, true}, {synthetic, foreign, false}} {
		for file, data := range map[string]string{path: tc.first, copied: tc.second} {
			if err := os.WriteFile(file, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if got := ExternalConversations(map[string]string{id: project})[id]; got != tc.want {
			t.Errorf("two transcripts: got %t, want %t", got, tc.want)
		}
	}
	if err := os.WriteFile(copied, []byte(human), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !ExternalConversations(map[string]string{id: project})[id] {
		t.Error("missed a transcript filed under a worktree")
	}
	if err := os.Remove(copied); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "elsewhere")
	if err := os.WriteFile(target, []byte(human), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skip(err)
	}
	if len(ExternalConversations(map[string]string{id: project})) != 0 {
		t.Error("followed transcript symlink")
	}
}

func TestPersonWroteReadsOnlyNewRows(t *testing.T) {
	const id = "e624c61d-bf65-4032-b7ce-f2ffc7f0f764"
	row := func(origin string) string {
		return fmt.Sprintf(`{"type":"user","sessionId":%q,"entrypoint":"cli","userType":"external","isSidechain":false,"turnOrigin":%q,"origin":{"kind":"human"}}`, id, origin) + "\n"
	}
	path := filepath.Join(t.TempDir(), id+".jsonl")
	check := func(data string, want bool) scanned {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if got := personWrote(f, id); got != want {
			t.Fatalf("got %t, want %t", got, want)
		}
		return transcripts.read[f.Name()]
	}
	agent, person := row("peer"), row("human")
	if at := check(agent+person[:20], false).at; at != int64(len(agent)) {
		t.Fatalf("an unfinished row counts as read: %d", at)
	}
	check(agent+person, true)
	check(agent+person+agent, true)
	// A file that was written anew is read from its start.
	check(agent+agent+agent, false)
	check(person, true)
	check("", false)
}
