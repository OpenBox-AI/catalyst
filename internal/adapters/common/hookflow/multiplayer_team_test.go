package hookflow

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/multiplayer"
)

func TestMultiplayerTellsAboutTeammatesFromTheLanesList(t *testing.T) {
	s := withMultiplayerStore(t)
	t.Setenv(devconfig.EnvHome, t.TempDir())
	t.Setenv(devconfig.EnvTeamPresence, "1")
	repo := mpRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[remote \"origin\"]\n\turl = git@github.com:example-co/example-fe.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var bob multiplayer.Teammate
	bob.SessionRef, bob.Developer.DisplayName, bob.Tool = strings.Repeat("b", 32), "Bob", "codex"
	bob.Branch, bob.Areas, bob.GoalTitle, bob.LastSeenAt = "feat/invoice", []string{"web/invoice"}, "ship the invoice page", time.Now()
	if err := s.SaveTeam(multiplayer.TeamCache{Repo: "github.com/example-co/example-fe", FetchedAt: time.Now(), Teammates: []multiplayer.Teammate{bob}}); err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	me := MultiplayerEvent{Scope: mpScope("claude-code", "claude-1", repo), Main: true}
	n := MultiplayerNote(logger, "SessionStart", me)
	for _, want := range []string{"1 teammate's session", `"Bob", Codex on "feat/invoice"`, `works in "web/invoice"`} {
		if !strings.Contains(n, want) {
			t.Fatalf("start note lacks %q:\n%s", want, n)
		}
	}
	if n := MultiplayerNote(logger, "UserPromptSubmit", me); n != "" {
		t.Fatalf("an unchanged team was told again: %q", n)
	}
	edit, _ := json.Marshal(map[string]string{"file_path": filepath.Join(repo, "web", "invoice", "page.tsx"), "content": "x"})
	me.Tool, me.Input, me.Cwd = "Write", edit, repo
	if n := MultiplayerNote(logger, "PostToolUse", me); !strings.Contains(n, `"web/invoice/page.tsx" is in "web/invoice", where "Bob" works`) {
		t.Fatalf("edit warning: %q", n)
	}
	// With team presence off, nothing about teammates.
	t.Setenv(devconfig.EnvTeamPresence, "0")
	if n := MultiplayerNote(logger, "PostToolUse", me); n != "" {
		t.Fatalf("off, yet: %q", n)
	}
}
