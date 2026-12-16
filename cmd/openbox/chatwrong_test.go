package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const chatWrongRule = "R-chat"

// chatWrongSeed traces n "Action N: Wrong" labels for one repository rule,
// through the call the hook makes, plus answers to the same rule when
// answers > 0 (none of them wrong). It returns the labels' ids.
func chatWrongSeed(t *testing.T, n, answers int) []string {
	t.Helper()
	approvalsigtest.Confirmed(t, false)
	dir := t.TempDir()
	t.Setenv(trace.EnvDir, dir)
	at := todayNow.Add(-3 * time.Hour)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time {
		at = at.Add(time.Minute)
		return at
	}}))
	var ids []string
	for i := range n {
		s := constraints.State{SessionID: "sess-chat", Extracted: constraints.Memory{Goal: constraints.Goal{Text: "goal", Revision: 1}}}
		q, _ := constraints.AskCatalyst(&s, constraints.CatalystQuestion{Action: "a", Basis: "b", Findings: "f", Tool: "Bash",
			Summary: "SENTINEL_SUMMARY the agent's words", Held: []constraints.CatalystHeldCheck{{Check: "repo", Rule: chatWrongRule}}}, at)
		res := constraints.LabelCatalystWrong(&s, s.SessionID, q.Sequence, "event-"+string(rune('a'+i)), at)
		if res.Status != constraints.CatalystApplied {
			t.Fatalf("label %d = %+v", i, res)
		}
		constraints.EmitCatalystWrongLabels("claude-code", s.SessionID, res)
		ids = append(ids, res.Wrong.IDs[0])
	}
	for range answers {
		constraints.EmitCheckLabel(constraints.CheckLabel{Provider: "claude-code", SessionID: "sess-chat", Check: "repo", Rule: chatWrongRule,
			Tool: "Bash", Answer: constraints.DriftAckDecline})
	}
	return ids
}

func chatWrongRow(t *testing.T, home string) checksRow {
	t.Helper()
	code, out, errOut := checksRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	var rep checksReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Rows {
		if r.Check == "repo" && r.Rule == chatWrongRule {
			return r
		}
	}
	t.Fatalf("no row for the chat labels: %s", out)
	return checksRow{}
}

// A chat label shows in its own column and nowhere else: not as an answer,
// not in Wrong, never raising the flag, never in the corpus export, and it
// changes no measured mode.
func TestChatWrongCountsTowardNothing(t *testing.T) {
	home := todayHome(t)
	chatWrongSeed(t, checksFlagMinAnswers+1, checksFlagMinAnswers)
	r := chatWrongRow(t, home)
	if r.ChatWrong != checksFlagMinAnswers+1 || r.Answers != checksFlagMinAnswers || r.Wrong != 0 || r.Real != checksFlagMinAnswers || r.Flagged {
		t.Fatalf("row = %+v", r)
	}
	code, out, _ := checksRun(t, home)
	if code != exitOK || !strings.Contains(out, "CHAT WRONG") || !strings.Contains(out, "they count toward nothing") {
		t.Fatalf("text report = %s", out)
	}
	path := filepath.Join(t.TempDir(), "labels.jsonl")
	if code, _, errOut := checksRun(t, home, "--export-corpus", path); code != exitOK {
		t.Fatalf("export: exit %d; %s", code, errOut)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var row struct{ Label string }
		if err := json.Unmarshal([]byte(line), &row); err != nil || row.Label != constraints.LabelReal {
			t.Fatalf("export row %q (%v): only the real answers belong there", line, err)
		}
	}
	if s, err := earned.Load(store.Dir(home)); err != nil || len(s.Events) != 0 {
		t.Fatalf("earned = %+v, %v", s, err)
	}
	// The quality card counts no chat label as marked wrong.
	_, rv, _ := reviewRun(t, home, "--json")
	var v reviewView
	if err := json.Unmarshal([]byte(rv), &v); err != nil {
		t.Fatal(err)
	}
	if v.Quality != nil && v.Quality.MarkedWrong != 0 {
		t.Fatalf("quality = %+v", v.Quality)
	}
	for _, rule := range v.Rules {
		if rule.Rule == chatWrongRule && (rule.Wrong != 0 || rule.Noisy) {
			t.Fatalf("review counted a chat label: %+v", rule)
		}
	}
}

// review lists each chat label with the command that confirms it, and no
// text the agent wrote; the developer's confirmation outside the agent turns
// it into a wrong mark through `checks wrong`, after which review no longer
// lists it and the report counts it in Wrong.
func TestReviewOffersToConfirmAChatLabel(t *testing.T) {
	home := todayHome(t)
	ids := chatWrongSeed(t, 2, 0)
	code, out, errOut := reviewRun(t, home)
	if code != exitOK || !strings.Contains(out, "Called wrong in the agent's chat (2, not counted)") ||
		!strings.Contains(out, "openbox checks wrong "+ids[0]) || !strings.Contains(out, "outside the agent") {
		t.Fatalf("exit %d; out=%s stderr=%s", code, out, errOut)
	}
	_, js, _ := reviewRun(t, home, "--json")
	for _, text := range []string{out, js} {
		if strings.Contains(text, "SENTINEL") {
			t.Fatalf("review shows the agent's words: %s", text)
		}
	}
	var v reviewView
	if err := json.Unmarshal([]byte(js), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.ChatWrong) != 2 || v.ChatWrong[0].ID != ids[1] || v.ChatWrong[0].Confirm != "openbox checks wrong "+ids[1] ||
		v.ChatWrong[0].Check != "repo" || v.ChatWrong[0].Rule != chatWrongRule || v.ChatWrong[0].Tool != "Bash" {
		t.Fatalf("chat_wrong = %+v", v.ChatWrong)
	}

	// Refused in a governed agent session: nothing is recorded.
	t.Run("agent session", func(t *testing.T) {
		t.Setenv("CLAUDECODE", "1")
		if code, _, errOut := wrongRun(t, ids[0]); code != exitError || !strings.Contains(errOut, "checks wrong") {
			t.Fatalf("exit %d; stderr=%s", code, errOut)
		}
	})
	if r := chatWrongRow(t, home); r.Wrong != 0 {
		t.Fatalf("a refused confirmation counted: %+v", r)
	}

	code, out, errOut = wrongRun(t, ids[0])
	if code != exitOK || !strings.Contains(out, "marked wrong") || strings.Contains(out, "SENTINEL") {
		t.Fatalf("confirm: exit %d, out=%q, stderr=%s", code, out, errOut)
	}
	if code, out, _ := wrongRun(t, ids[0]); code != exitOK || !strings.Contains(out, "already marked wrong") {
		t.Fatalf("confirm again: exit %d, out=%q", code, out)
	}
	r := chatWrongRow(t, home)
	if r.Wrong != 1 || r.Answers != 1 || r.ChatWrong != 2 {
		t.Fatalf("after the confirmation the row = %+v", r)
	}
	_, js, _ = reviewRun(t, home, "--json")
	v = reviewView{}
	if err := json.Unmarshal([]byte(js), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.ChatWrong) != 1 || v.ChatWrong[0].ID != ids[1] {
		t.Fatalf("after the confirmation chat_wrong = %+v", v.ChatWrong)
	}
	// The confirmed mark is an ordinary wrong label: the export carries it,
	// as the Catalyst question it answers.
	path := filepath.Join(t.TempDir(), "labels.jsonl")
	if code, _, errOut := checksRun(t, home, "--export-corpus", path); code != exitOK {
		t.Fatalf("export: exit %d; %s", code, errOut)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var row struct{ Check, Rule, Label, Action, Tool string }
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &row); err != nil {
		t.Fatalf("export = %s: %v", raw, err)
	}
	if row.Check != "repo" || row.Rule != chatWrongRule || row.Label != constraints.LabelFalse || row.Action != "ask" || row.Tool != "Bash" {
		t.Fatalf("export row = %+v", row)
	}
	if s, err := earned.Load(store.Dir(home)); err != nil || len(s.Events) != 0 {
		t.Fatalf("a Catalyst rule's mark reached the measured modes: %+v, %v", s, err)
	}
}
