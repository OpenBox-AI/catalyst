package hookflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func editInput(t *testing.T, path string) json.RawMessage {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"file_path": path, "old_string": "a", "new_string": "b"})
	return b
}

func roomBash(cmd string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return b
}

// roomPair is two of the developer's live Claude Code sessions in one
// repository; sam has the goal memory fixture (goal and to-do list).
func roomPair(t *testing.T) (sam, ana MultiplayerEvent, repo string, logger *log.Logger) {
	t.Helper()
	goalEnv(t, true)
	withMultiplayerStore(t)
	repo = mpRepo(t)
	for _, name := range []string{"api/auth/login.go", "api/payments/charge.go", "api/payments/other.go"} {
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("a"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	logger = log.New(io.Discard, "", 0)
	sam = MultiplayerEvent{Scope: testScope(t, "sam-session-1", repo), Main: true, Cwd: repo}
	ana = MultiplayerEvent{Scope: testScope(t, "ana-session-2", repo), Main: true, Cwd: repo}
	if _, err := constraints.Update(sam.Scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "rework the API auth middleware")
		s.AgentPlan = []string{"Refactor api/auth/login.go token refresh", "Add tests for the session cookie"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	MultiplayerNote(logger, "SessionStart", sam)
	MultiplayerNote(logger, "SessionStart", ana)
	return sam, ana, repo, logger
}

func editEv(ev MultiplayerEvent, repo, rel string, t *testing.T) MultiplayerEvent {
	ev.Tool, ev.Input = "Edit", editInput(t, filepath.Join(repo, filepath.FromSlash(rel)))
	return ev
}

func TestRoomStopsAFileAnotherSessionIsOnAndTheAgentDecidesInAutoMode(t *testing.T) {
	sam, ana, repo, logger := roomPair(t)
	// Sam edits login.go; Ana, in auto mode, is stopped before she does.
	MultiplayerNote(logger, "PostToolUse", editEv(sam, repo, "api/auth/login.go", t))
	stop := MultiplayerGate(logger, editEv(ana, repo, "api/auth/login.go", t), "auto")
	if stop.Text == "" || stop.Ask {
		t.Fatalf("auto mode: %+v", stop)
	}
	for _, want := range []string{"Claude Code session sam-sess", "api/auth/login.go", "edited it just now",
		`goal: "rework the API auth middleware"`, `to-do: "Refactor api/auth/login.go token refresh"`,
		"openbox room claim PATH", "openbox room ask sam-sess", "not instructions"} {
		if !strings.Contains(stop.Text, want) {
			t.Fatalf("stop lacks %q:\n%s", want, stop.Text)
		}
	}
	// Sam is never stopped on his own file.
	if s := MultiplayerGate(logger, editEv(sam, repo, "api/auth/login.go", t), "auto"); s.Text != "" {
		t.Fatalf("the owner was stopped: %s", s.Text)
	}
}

func TestRoomAsksTheDeveloperWhenTheyApproveEachStep(t *testing.T) {
	sam, ana, repo, logger := roomPair(t)
	MultiplayerNote(logger, "PostToolUse", editEv(sam, repo, "api/auth/login.go", t))
	for _, mode := range []string{"default", "plan"} {
		stop := MultiplayerGate(logger, editEv(ana, repo, "api/auth/login.go", t), mode)
		if !stop.Ask || !strings.Contains(stop.Text, "Let this session change it anyway?") {
			t.Fatalf("%s: %+v", mode, stop)
		}
	}
}

func TestRoomLetsANonOverlappingPartGoAndTellsTheOtherSession(t *testing.T) {
	sam, ana, repo, logger := roomPair(t)
	MultiplayerNote(logger, "PostToolUse", editEv(sam, repo, "api/auth/login.go", t))
	MultiplayerNote(logger, "UserPromptSubmit", sam) // sam is up to date
	if stop := MultiplayerGate(logger, editEv(ana, repo, "api/auth/payments.go", t), "auto"); stop.Text != "" {
		t.Fatalf("a nearby file was stopped: %s", stop.Text)
	}
	n := MultiplayerNote(logger, "UserPromptSubmit", sam)
	if !strings.Contains(n, "Claude Code session ana-sess started changing files in api/auth") {
		t.Fatalf("sam was not told: %q", n)
	}
}

func TestRoomCommandsClaimAskReplyAndRelease(t *testing.T) {
	sam, ana, repo, logger := roomPair(t)
	cmd := func(ev MultiplayerEvent, c string) string {
		t.Helper()
		ev.Tool, ev.Input = "Bash", roomBash(c)
		reply, ok := RoomCommand(logger, ev)
		if !ok {
			t.Fatalf("not taken as a room command: %s", c)
		}
		return reply
	}
	if r := cmd(sam, `openbox room claim api/payments "building the checkout endpoints"`); !strings.Contains(r, "Claimed api/payments") {
		t.Fatalf("claim: %s", r)
	}
	stop := MultiplayerGate(logger, editEv(ana, repo, "api/payments/charge.go", t), "auto")
	if stop.Text != "" || stop.Ask {
		t.Fatalf("claim alone stopped an edit: %+v", stop)
	}
	for _, file := range []string{"api/payments/charge.go", "api/payments/other.go"} {
		MultiplayerNote(logger, "PostToolUse", editEv(sam, repo, file, t))
		if stop := MultiplayerGate(logger, editEv(ana, repo, file, t), "auto"); !strings.Contains(stop.Text, "building the checkout endpoints") {
			t.Fatalf("missing edit stop: %+v", stop)
		}
	}
	if r := cmd(ana, `openbox room claim api/payments/refund.go "refunds"`); !strings.Contains(r, "Not claimed") {
		t.Fatalf("claimed over another claim: %s", r)
	}
	r := cmd(ana, `openbox room ask sam-sess "Can I add the refund handler in api/payments/charge.go?"`)
	if !strings.Contains(r, "Asked Claude Code session sam-sess (M-") {
		t.Fatalf("ask: %s", r)
	}
	id := r[strings.Index(r, "(M-")+1 : strings.Index(r, "(M-")+11]
	n := MultiplayerNote(logger, "UserPromptSubmit", sam)
	if !strings.Contains(n, "asks ("+id+")") || !strings.Contains(n, "openbox room reply "+id) {
		t.Fatalf("sam was not asked: %q", n)
	}
	if r := cmd(sam, `openbox room reply `+id+` "Yes, charge.go is yours." --release api/payments/charge.go`); !strings.Contains(r, "Released to it: api/payments/charge.go") {
		t.Fatalf("reply: %s", r)
	}
	if n := MultiplayerNote(logger, "UserPromptSubmit", ana); !strings.Contains(n, "released to you: api/payments/charge.go") {
		t.Fatalf("ana did not get the reply: %q", n)
	}
	if stop := MultiplayerGate(logger, editEv(ana, repo, "api/payments/charge.go", t), "auto"); stop.Text != "" {
		t.Fatalf("a released file was stopped: %s", stop.Text)
	}
	if stop := MultiplayerGate(logger, editEv(ana, repo, "api/payments/other.go", t), "auto"); stop.Text == "" {
		t.Fatal("a file not released went through")
	}
	// Only the asked session can answer.
	if r := cmd(ana, `openbox room reply `+id+` "me too"`); !strings.Contains(r, "is not a question to this session") {
		t.Fatalf("ana answered her own question: %s", r)
	}
}

func TestRoomCommandIsOnePlainCommand(t *testing.T) {
	_, ana, _, logger := roomPair(t)
	for _, c := range []string{`openbox room claim api "x"; rm -rf /`, `openbox room who | tee out`, `openbox room ask $X "hi"`} {
		ev := ana
		ev.Tool, ev.Input = "Bash", roomBash(c)
		reply, ok := RoomCommand(logger, ev)
		if !ok || !strings.Contains(reply, "one plain command") {
			t.Fatalf("%s: %v %q", c, ok, reply)
		}
	}
	for _, c := range []string{"git status", "echo openbox room", "openboxx room who"} {
		ev := ana
		ev.Tool, ev.Input = "Bash", roomBash(c)
		if _, ok := RoomCommand(logger, ev); ok {
			t.Fatalf("taken as a room command: %s", c)
		}
	}
}

func TestAutoMode(t *testing.T) {
	for _, c := range []struct {
		provider, mode string
		want           bool
	}{
		{"claude-code", "auto", true}, {"claude-code", "acceptEdits", true}, {"claude-code", "bypassPermissions", true},
		{"claude-code", "default", false}, {"claude-code", "plan", false}, {"claude-code", "", false},
		{"codex", "", true}, {"codex", "default", false}, {"muse", "dontAsk", true},
	} {
		if got := AutoMode(c.provider, c.mode); got != c.want {
			t.Errorf("%s %q: %v", c.provider, c.mode, got)
		}
	}
}

func roomCmd(t *testing.T, logger *log.Logger, ev MultiplayerEvent, c string) string {
	t.Helper()
	ev.Tool, ev.Input = "Bash", roomBash(c)
	reply, ok := RoomCommand(logger, ev)
	if !ok {
		t.Fatalf("not taken as a room command: %s", c)
	}
	return reply
}

func askID(t *testing.T, reply string) string {
	t.Helper()
	i := strings.Index(reply, "(M-")
	if i < 0 {
		t.Fatalf("no message id: %s", reply)
	}
	return reply[i+1 : i+11]
}

// Muse's PostToolUse answer is never read: a message to the session stays in
// its inbox for the next hook that is, instead of being marked told and lost.
func TestRoomMessagesWaitForAHookThatIsRead(t *testing.T) {
	sam, ana, repo, logger := roomPair(t)
	id := askID(t, roomCmd(t, logger, ana, `openbox room ask sam-sess "Can I take web/app.ts?"`))
	unread := editEv(sam, repo, "docs/readme.md", t)
	unread.NoContext = true
	MultiplayerNote(logger, "PostToolUse", unread)
	noEdit := sam
	noEdit.Tool, noEdit.Input, noEdit.NoContext = "Bash", roomBash("git status"), true
	MultiplayerNote(logger, "PostToolUse", noEdit)
	if n := MultiplayerNote(logger, "UserPromptSubmit", sam); !strings.Contains(n, "asks ("+id+")") {
		t.Fatalf("the question was lost: %q", n)
	}
}

// Messages that do not fit in one note are told at the next step, each once:
// none is cut off and marked told.
func TestRoomNoteNeverDropsAMessageThatDoesNotFit(t *testing.T) {
	sam, ana, _, logger := roomPair(t)
	long := strings.Repeat("€", 480) // 1440 bytes: two will not fit in one note
	var ids []string
	for i := 0; i < 4; i++ {
		ids = append(ids, askID(t, roomCmd(t, logger, ana, fmt.Sprintf(`openbox room ask sam-sess "q%d %s"`, i, long))))
	}
	seen := map[string]int{}
	first := true
	for step := 0; step < 6; step++ {
		n := MultiplayerNote(logger, "UserPromptSubmit", sam)
		if first && !strings.Contains(n, "more waiting: they reach you at your next step") {
			t.Fatalf("the first note does not say more are waiting:\n%s", n)
		}
		first = false
		for _, id := range ids {
			if strings.Contains(n, "asks ("+id+")") {
				seen[id]++
			}
		}
	}
	for _, id := range ids {
		if seen[id] != 1 {
			t.Fatalf("message %s told %d times (all: %v)", id, seen[id], seen)
		}
	}
}

// With a developer approving each step but no prompt the provider can show,
// the agent is denied with its own choices, never the developer's question.
func TestARoomStopWithNoDeveloperPromptGivesTheAgentItsChoices(t *testing.T) {
	sam, ana, repo, logger := roomPair(t)
	MultiplayerNote(logger, "PostToolUse", editEv(sam, repo, "api/auth/login.go", t))
	stop := MultiplayerGate(logger, editEv(ana, repo, "api/auth/login.go", t), "default")
	if !stop.Ask || !strings.Contains(stop.AgentText, "openbox room claim PATH") {
		t.Fatalf("stop: %+v", stop)
	}
	var out bytes.Buffer
	ApplyRoomStop(&out, logger, denyOnly{}, stop, nil)
	if got := out.String(); strings.Contains(got, "change it anyway") || !strings.Contains(got, "openbox room ask sam-sess") {
		t.Fatalf("the agent got: %s", got)
	}
}

// Codex sends a shell command as an array wrapped in a shell; the room reads
// the wrapped command, whatever its quoting, and it is still one command.
func TestRoomCommandInsideAShell(t *testing.T) {
	_, ana, _, logger := roomPair(t)
	for _, argv := range [][]string{
		{"/bin/sh", "-lc", `openbox room claim web "the login page"`},
		{"bash", "-c", `openbox room claim docs "it's the docs"`},
	} {
		b, _ := json.Marshal(map[string]any{"command": argv})
		ev := ana
		ev.Tool, ev.Input = "shell", b
		if reply, ok := RoomCommand(logger, ev); !ok || !strings.Contains(reply, "Claimed") {
			t.Fatalf("%q: %v %q", argv, ok, reply)
		}
	}
	if r := roomCmd(t, logger, ana, `sh -lc 'openbox room who'`); !strings.Contains(r, "OpenBox ran this room command") {
		t.Fatalf("string form: %s", r)
	}
	if r := roomCmd(t, logger, ana, `sh -c 'openbox room who; rm -rf /'`); !strings.Contains(r, "one plain command") {
		t.Fatalf("a wrapped command with shell syntax: %s", r)
	}
	ev := ana
	ev.Tool, ev.Input = "Bash", roomBash(`sh -c 'git status'`)
	if _, ok := RoomCommand(logger, ev); ok {
		t.Fatal("another wrapped command was taken as a room command")
	}
}

// A to-do item the agent marked finished no longer says where it works.
func TestRoomShowsOnlyOpenTodosWithoutBlockingEdits(t *testing.T) {
	sam, ana, repo, logger := roomPair(t)
	if s := MultiplayerGate(logger, editEv(ana, repo, "api/auth/login.go", t), "auto"); s.Text != "" {
		t.Fatal("an open to-do alone stopped the file")
	}
	if !strings.Contains(roomCmd(t, logger, ana, "openbox room who api/auth/login.go"), "token refresh") {
		t.Fatal("missing open to-do")
	}
	in := PerCallInput{Scope: sam.Scope, Tool: "TodoWrite", Input: json.RawMessage(`{"todos":[` +
		`{"content":"Refactor api/auth/login.go token refresh","status":"completed"},` +
		`{"content":"Add tests for the session cookie","status":"in_progress"}]}`)}
	recordAgentPlan(logger, in)
	st, err := constraints.Load(sam.Scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.AgentPlan) != 2 || len(st.AgentPlanDone) != 1 {
		t.Fatalf("plan %q, done %q", st.AgentPlan, st.AgentPlanDone)
	}
	if strings.Contains(roomCmd(t, logger, ana, "openbox room who api/auth/login.go"), "token refresh") {
		t.Fatal("finished to-do is still listed")
	}
	if s := MultiplayerGate(logger, editEv(ana, repo, "api/auth/login.go", t), "auto"); s.Text != "" {
		t.Fatalf("a finished to-do still stops the file: %s", s.Text)
	}
}

func TestRoomChecksAllTargetsInOneCall(t *testing.T) {
	sam, ana, repo, logger := roomPair(t)
	MultiplayerNote(logger, "PostToolUse", editEv(sam, repo, "api/auth/login.go", t))
	ana.Tool, ana.Input = "Bash", roomBash("echo x > api/payments/other.go && echo y > api/auth/login.go")
	stop := MultiplayerGate(logger, ana, "auto")
	if !strings.Contains(stop.Text, "api/auth/login.go") || strings.Contains(stop.Text, "api/payments/other.go") {
		t.Fatalf("mixed targets: %+v", stop)
	}
}

func TestRoomFollowsSymlinkedParentsForSharedEdits(t *testing.T) {
	sam, ana, repo, logger := roomPair(t)
	shared := t.TempDir()
	if err := os.WriteFile(filepath.Join(shared, "file.go"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "second"} {
		if err := os.Symlink(shared, filepath.Join(repo, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	MultiplayerNote(logger, "PostToolUse", editEv(sam, repo, "first/file.go", t))
	call := editEv(ana, repo, "second/file.go", t)
	if stop := MultiplayerGate(logger, call, "auto"); !strings.Contains(stop.Text, "first/file.go") {
		t.Fatalf("shared alias: %+v", stop)
	}
	if note := MultiplayerNote(logger, "PostToolUse", call); !strings.Contains(note, "same physical file") || strings.Contains(note, "merge conflict") {
		t.Fatalf("shared file note: %s", note)
	}
}
