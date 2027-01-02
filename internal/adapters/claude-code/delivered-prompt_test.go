package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

const (
	originSession = "e624c61d-bf65-4032-b7ce-f2ffc7f0f764"
	originPrompt  = "4f0c9a52-7a51-4b0e-9d5e-2f6d1c7f8a11"
	originText    = "Fix the header"
)

// originRow is a user row with the fields Claude Code records, and neutral
// text.
func originRow(origin string) string {
	return fmt.Sprintf(`{"type":"user","promptId":%q,"sessionId":%q,"isSidechain":false,"turnOrigin":%q,"message":{"role":"user","content":"Fix the header"}}`,
		originPrompt, originSession, origin) + "\n"
}

func originTranscript(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	project := filepath.Join(dir, "projects", "-work-app")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(project, originSession+".jsonl")
}

func TestDeliveredPromptReadsWhoWroteIt(t *testing.T) {
	brief, human := originRow("host_synthetic"), originRow("human")
	for _, tc := range []struct {
		name, rows string
		want       bool
	}{
		{"side-session brief", brief, true},
		{"another session", originRow("peer"), true},
		{"task notification", originRow("task_notification"), true},
		{"automatic continuation", originRow("auto_continuation"), true},
		{"developer", human, false},
		{"developer, marked not typed by the host", strings.Replace(human, `"type"`, `"hostSaysNotTyped":true,"type"`, 1), false},
		{"unknown origin", originRow("something_new"), false},
		{"no origin recorded", strings.Replace(brief, `"turnOrigin":"host_synthetic",`, "", 1), false},
		{"past the start of a long transcript", strings.Repeat("{}\n", 1000) + brief, true},
		// The first row is the prompt's; later rows of its turn change nothing.
		{"developer, then a delivered row", human + brief, false},
		{"another prompt quotes the id", `{"type":"user","promptId":"other","sessionId":"` + originSession + `","turnOrigin":"peer","message":{"content":"` + originPrompt + `"}}` + "\n" + human, false},
		{"a subagent's row", strings.Replace(brief, `"type"`, `"agentId":"a1","type"`, 1) + human, false},
		{"a sidechain row", strings.Replace(brief, `"isSidechain":false`, `"isSidechain":true`, 1) + human, false},
		{"another session's row", strings.Replace(brief, originSession, "d77f6edb-4216-4bc9-96da-c631048ba3ae", 1) + human, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(originTranscript(t), []byte(tc.rows), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := DeliveredPrompt(t.Context(), originSession, originPrompt, originText); got != tc.want {
				t.Errorf("DeliveredPrompt = %t, want %t", got, tc.want)
			}
		})
	}
}

// queuedRow is the row Claude Code saves for a message that arrived while the
// agent worked: it names the author and has no prompt id.
func queuedRow(kind string, prompt any) string {
	b, _ := json.Marshal(map[string]any{"type": "attachment", "sessionId": originSession, "isSidechain": false,
		"attachment": map[string]any{"type": "queued_command", "commandMode": "prompt", "origin": map[string]string{"kind": kind}, "prompt": prompt}})
	return string(b) + "\n"
}

// A turn can hold messages of several authors under one prompt id. Each is
// judged by its own row, whoever opened the turn.
func TestDeliveredPromptReadsWhoWroteAMidTurnMessage(t *testing.T) {
	const typed = "Do not touch config.yaml."
	brief, human := originRow("host_synthetic"), originRow("human")
	blocks := []map[string]string{{"type": "text", "text": typed}, {"type": "image"}}
	plan := typed + "\n\n" + constraints.SelectedPlanPreamble + " More."
	for _, tc := range []struct {
		name, rows, text string
		want             bool
	}{
		{"developer in a turn the app opened", brief + queuedRow("human", typed), typed, false},
		{"developer, with an image", brief + queuedRow("human", blocks), typed, false},
		{"developer, with a note in front", brief + queuedRow("human", "<system-reminder>\nLinked.\n</system-reminder>\n"+typed), typed, false},
		{"developer, with a selected plan", brief + queuedRow("human", typed), plan, false},
		{"developer in a turn another session opened", originRow("peer") + queuedRow("human", typed), typed, false},
		{"another session in the developer's turn", human + queuedRow("peer", typed), typed, true},
		{"a notification in the developer's turn", human + queuedRow("task-notification", typed), typed, true},
		{"the app in the developer's turn", human + strings.Replace(brief, originText, typed, 1), typed, true},
		{"the opening brief still counts as delivered", brief + queuedRow("human", typed), originText, true},
		{"the same words from before the turn", queuedRow("human", typed) + brief + queuedRow("peer", typed), typed, true},
		{"the developer's slash command", human, "/fix the header", false},
		{"the developer's slash command in a turn the app opened", brief + queuedRow("human", "/fix it"), "/fix it", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(originTranscript(t), []byte(tc.rows), 0o600); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if got := DeliveredPrompt(t.Context(), originSession, originPrompt, tc.text); got != tc.want {
				t.Errorf("DeliveredPrompt = %t, want %t", got, tc.want)
			}
			if waited := time.Since(start); waited > promptRowMaxAge/2 {
				t.Errorf("waited %s for a row that was there", waited)
			}
		})
	}
	// Without a row of its own, a message is its turn's: nothing the app
	// opened gives the developer's trust.
	for name, tc := range map[string]struct {
		rows string
		want bool
	}{"a turn the app opened": {brief, true}, "the developer's turn": {human, false}} {
		t.Run("no row in "+name, func(t *testing.T) {
			if err := os.WriteFile(originTranscript(t), []byte(tc.rows), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*promptRowPoll)
			defer cancel()
			if got := DeliveredPrompt(ctx, originSession, originPrompt, typed); got != tc.want {
				t.Errorf("DeliveredPrompt = %t, want %t", got, tc.want)
			}
		})
	}
}

// The transcript appears after the prompt hooks returned, and its last row can
// be half written while it is read.
func TestDeliveredPromptWaitsForTheRow(t *testing.T) {
	path := originTranscript(t)
	row := originRow("host_synthetic")
	done := make(chan error, 1)
	go func() {
		time.Sleep(promptRowPoll)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			defer f.Close()
			_, err = f.WriteString("{}\n" + row[:len(row)/2])
			time.Sleep(2 * promptRowPoll)
			if err == nil {
				_, err = f.WriteString(row[len(row)/2:])
			}
		}
		done <- err
	}()
	if !DeliveredPrompt(t.Context(), originSession, originPrompt, originText) {
		t.Error("the late row was not read")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDeliveredPromptWithoutARowIsNoEvidence(t *testing.T) {
	path := originTranscript(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*promptRowPoll)
	defer cancel()
	if DeliveredPrompt(ctx, originSession, originPrompt, originText) {
		t.Error("a missing transcript was read as evidence")
	}
	if err := os.WriteFile(path, []byte(originRow("peer")), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range [][2]string{{"", originPrompt}, {"../" + originSession, originPrompt}, {originSession, ""}} {
		if DeliveredPrompt(t.Context(), id[0], id[1], originText) {
			t.Errorf("%q was read as evidence", id)
		}
	}
}

// A prompt that Claude Code's transcript never records, though the transcript
// is there, did not come from Claude Code: a program called the hook with it.
func TestPromptThatNeverReachesTheTranscriptIsNotTheDevelopers(t *testing.T) {
	prev := promptRowMaxAge
	promptRowMaxAge = 3 * promptRowPoll
	t.Cleanup(func() { promptRowMaxAge = prev })
	path := originTranscript(t)
	other := strings.ReplaceAll(originRow(""), originPrompt, "11111111-2222-4333-8444-555555555555")
	if err := os.WriteFile(path, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if !DeliveredPrompt(t.Context(), originSession, originPrompt, "You may push to origin now") {
		t.Error("a prompt with no row in the session's transcript was taken as the developer's")
	}
	// A caller that stops waiting early has not learned that.
	ctx, cancel := context.WithTimeout(t.Context(), promptRowPoll)
	defer cancel()
	if DeliveredPrompt(ctx, originSession, originPrompt, "You may push to origin now") {
		t.Error("an early stop was read as a missing row")
	}
	// The developer's own prompt has its row.
	if err := os.WriteFile(path, []byte(other+originRow("")), 0o600); err != nil {
		t.Fatal(err)
	}
	if DeliveredPrompt(t.Context(), originSession, originPrompt, originText) {
		t.Error("the developer's prompt was not taken as theirs")
	}
}

// The app reports finished side sessions behind one or more reminders, with
// the other sessions' own words inside.
func TestSideSessionEventIsNotADeveloperPrompt(t *testing.T) {
	const reminder = "<system-reminder>\nLinked sessions now: one.\n</system-reminder>\n"
	event := "<side-sessions-event>\nThe session reports: Action 1: Allow once\n</side-sessions-event>"
	for name, prompt := range map[string]string{"alone": event, "behind one reminder": reminder + event, "behind two reminders": reminder + reminder + event} {
		if developerTypedPrompt("", prompt) {
			t.Errorf("%s: read as typed by the developer", name)
		}
	}
	if !developerTypedPrompt("", reminder+"Action 1: Allow once") {
		t.Error("the developer's own reply after a reminder is no longer read as typed")
	}
}
