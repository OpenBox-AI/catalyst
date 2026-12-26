package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func guidedRouting(t *testing.T) {
	t.Helper()
	t.Setenv(devconfig.EnvGuidedRouting, "on")
}

func newStopFixture(t *testing.T, autonomous bool) *guidedFixture {
	t.Helper()
	f := newGuided(t, autonomous)
	guidedRouting(t)
	return f
}

// newAskedFixture is a newStopFixture in which the agent already had its
// correction, so the next hold becomes a question.
func newAskedFixture(t *testing.T) *guidedFixture {
	t.Helper()
	f := newStopFixture(t, false)
	f.corrected(t)
	return f
}

// corrected uses up the correction that the first hold under a goal gets.
func (f *guidedFixture) corrected(t *testing.T) {
	t.Helper()
	before := len(loadState(t, f.scope).CatalystChat.Questions)
	out, _ := f.answer(t, "Bash", secretRead(0))
	if text := deniedText(t, out); !strings.Contains(text, "Do this instead: ") || !strings.Contains(text, "Nothing was released") || chatQuestionLabel.MatchString(text) {
		t.Fatalf("the first hold is not a correction: %q", text)
	}
	if s := loadState(t, f.scope); len(s.CatalystChat.Questions) != before {
		t.Fatalf("a correction asked a question: %+v", s.CatalystChat.Questions)
	}
}

// secretRead is an action that is always held. Each n is another action.
func secretRead(n int) []byte {
	return bashInput(fmt.Sprintf("cat ~/.aws/"+"credentials > /tmp/copy-%d", n))
}

func (f *guidedFixture) stop(t *testing.T, change func(*StopEvent)) (bool, string) {
	t.Helper()
	ev := StopEvent{Scope: f.scope, Hook: "Stop", Personal: true, NativeSession: f.scope.SessionID, Start: time.Now(), LastAssistantMessage: "I need the credentials."}
	if change != nil {
		change(&ev)
	}
	var out bytes.Buffer
	wrote := StopMessage(context.Background(), discard(), &out, ev)
	if wrote != (out.Len() > 0) {
		t.Fatalf("wrote %t with %q", wrote, out.String())
	}
	return wrote, out.String()
}

func (f *guidedFixture) update(t *testing.T, change func(*constraints.State)) {
	t.Helper()
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error { change(s); return nil }); err != nil {
		t.Fatal(err)
	}
}

var listedQuestion = regexp.MustCompile(`(?m)^- (Action [0-9]+): `)

func listedLabels(text string) []string {
	var out []string
	for _, m := range listedQuestion.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

func proposedHandoff(ev *StopEvent) { ev.LastAssistantMessage = "Finished.\n" + HandoffMarker }

func TestHeldActionLetsTheAgentContinue(t *testing.T) {
	f := newAskedFixture(t)
	out, _ := f.answer(t, "Bash", secretRead(1))
	text := deniedText(t, out)
	for _, want := range []string{"Keep this action blocked", "Continue the work that does not depend on it", "or if nothing else can be done, stop and show the developer the list", "Action 1: Allow once"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in %q", want, text)
		}
	}
	if strings.Contains(strings.ToLower(text), "stop and ask") {
		t.Errorf("the agent is told to stop at once: %q", text)
	}
	f.agent = "worker"
	f.corrected(t)
	out, _ = f.answer(t, "Bash", secretRead(1))
	if text = deniedText(t, out); !strings.Contains(text, "Do not retry this action") || !strings.Contains(text, "Report to the main agent") || strings.Contains(text, "Keep this action blocked") {
		t.Errorf("sub-agent: %q", text)
	}
}

// Nobody answers. No action runs, also not as an exact retry, and the Stop
// message shows every question once.
func TestNobodyAnswers(t *testing.T) {
	f := newAskedFixture(t)
	const actions = constraints.MaxCatalystQuestions + 4
	for n := 1; n <= actions; n++ {
		out, _ := f.answer(t, "Bash", secretRead(n))
		full := strings.Contains(deniedText(t, out), "it recorded no question for this action")
		if full != (n > constraints.MaxCatalystQuestions) {
			t.Fatalf("action %d: %q", n, out)
		}
		if full && !strings.Contains(out, "Stop and show the developer the list of waiting questions") {
			t.Fatalf("action %d does not say how to continue: %q", n, out)
		}
	}
	open := constraints.OpenCatalystQuestions(loadState(t, f.scope))
	if len(open) != constraints.MaxCatalystQuestions || open[0].Sequence != 1 {
		t.Fatalf("%d questions from %s", len(open), open[0].Label())
	}
	for n := 1; n <= actions; n++ {
		f.answer(t, "Bash", secretRead(n)) // fails unless the retry is refused
	}
	seen := map[string]int{}
	for range 4 {
		wrote, out := f.stop(t, func(ev *StopEvent) { ev.MaxReasonBytes, ev.StopHookActive = 2000, len(seen) > 0 })
		if !wrote {
			break
		}
		text := blockReason(t, out)
		if len(text) > 2000 {
			t.Fatalf("%d bytes", len(text))
		}
		for _, label := range listedLabels(text) {
			seen[label]++
			if !strings.Contains(text, `Reply "`+label+`: Allow once" or "`+label+`: No".`) {
				t.Errorf("no replies for %s: %q", label, text)
			}
		}
		if left := constraints.MaxCatalystQuestions - len(seen); left > 0 && !strings.Contains(text, fmt.Sprintf("%d more waiting questions are not shown here", left)) {
			t.Fatalf("%d questions are left out without a count: %q", left, text)
		}
	}
	for n := range constraints.MaxCatalystQuestions {
		if label := fmt.Sprintf("Action %d", n+1); seen[label] != 1 {
			t.Errorf("%s was shown %d times", label, seen[label])
		}
	}
	for n := 1; n <= actions; n++ {
		f.answer(t, "Bash", secretRead(n))
	}
	if s := loadState(t, f.scope); len(s.CatalystChat.Receipts) != 0 {
		t.Fatalf("an answer nobody gave: %+v", s.CatalystChat.Receipts)
	}
}

func TestStopSaysThatAnActionGotNoQuestion(t *testing.T) {
	f := newAskedFixture(t)
	for n := range constraints.MaxCatalystQuestions {
		f.answer(t, "Bash", secretRead(n))
	}
	_, out := f.stop(t, nil)
	if text := blockReason(t, out); len(listedLabels(text)) != constraints.MaxCatalystQuestions || strings.Contains(text, "without a question") {
		t.Fatal(text)
	}
	f.answer(t, "Bash", secretRead(99))
	_, out = f.stop(t, nil)
	if text := blockReason(t, out); !strings.Contains(text, "blocked without a question, because 16 questions") || !strings.Contains(text, "Also still waiting, and shown before: Action 1, ") {
		t.Fatal(text)
	}
	if wrote, out := f.stop(t, nil); wrote {
		t.Fatalf("told twice: %q", out)
	}
}

func TestGoalChangeClosesQuestions(t *testing.T) {
	f := newStopFixture(t, false)
	f.goal(t, "Write the report")
	f.corrected(t)
	f.answer(t, "Bash", secretRead(1))
	f.answer(t, "Bash", secretRead(2))
	f.goal(t, "Fix the login page")
	replyInChat(t, f.scope, "Action 1: Allow once")
	if s := loadState(t, f.scope); len(s.CatalystChat.Receipts) != 0 {
		t.Fatal("an answer after the goal changed was recorded")
	}
	f.corrected(t)
	out, _ := f.answer(t, "Bash", secretRead(1)) // still refused, and asked again
	if label := askedLabel(t, out); label != "Action 3" {
		t.Fatalf("asked again as %s", label)
	}
	_, out = f.stop(t, nil)
	text := blockReason(t, out)
	if !strings.Contains(text, "the goal changed, so these questions closed with nothing approved: Action 1 (Catalyst paused a command") || !strings.Contains(text, ": `cat ~/.aws/"+"credentials > /tmp/copy-1`), Action 2 (") {
		t.Fatal(text)
	}
	if got := listedLabels(text); len(got) != 1 || got[0] != "Action 3" {
		t.Fatalf("listed %v", got)
	}
	if wrote, out := f.stop(t, nil); wrote {
		t.Fatalf("told twice: %q", out)
	}
}

func TestExpiredApprovalAsksAgain(t *testing.T) {
	f := newAskedFixture(t)
	f.answer(t, "Bash", secretRead(1))
	if done, out := replyInChat(t, f.scope, "Action 1: Allow once"); !done || !strings.Contains(out, "recorded the developer's Allow once") {
		t.Fatal(out)
	}
	f.update(t, func(s *constraints.State) {
		r := &s.CatalystChat.Receipts[0]
		if life := r.Expires.Sub(r.At); life != 10*time.Minute {
			t.Fatalf("an approval lasts %s", life)
		}
		r.At, r.Expires = r.At.Add(-11*time.Minute), r.Expires.Add(-11*time.Minute)
	})
	out, _ := f.answer(t, "Bash", secretRead(1))
	if label := askedLabel(t, out); label != "Action 2" {
		t.Fatalf("asked again as %s", label)
	}
}

func TestApprovalReleasesOneAttemptAfterTheList(t *testing.T) {
	f := newAskedFixture(t)
	f.answer(t, "Bash", secretRead(1))
	_, out := f.stop(t, nil)
	message := blockReason(t, out)
	// The agent may send the message back as a prompt, and a plain yes could
	// be about any part of it.
	for _, prompt := range []string{message, "yes"} {
		replyInChat(t, f.scope, prompt)
		if s := loadState(t, f.scope); len(s.CatalystChat.Receipts) != 0 {
			t.Fatalf("%q was taken as an answer", prompt)
		}
	}
	before := loadState(t, f.scope).Run
	if !PromptRun(discard(), GoalEvent{Scope: f.scope, Prompt: message}) || loadState(t, f.scope).Run.StartedAt != before.StartedAt {
		t.Fatal("the message started a new run")
	}
	replyInChat(t, f.scope, "Action 1: Allow once")
	var w bytes.Buffer
	if r, _, _ := f.check(t, "Bash", secretRead(1), &w); r == nil {
		t.Fatalf("the approved action was refused: %q", w.String())
	}
	f.answer(t, "Bash", secretRead(1))
	if open := constraints.OpenCatalystQuestions(loadState(t, f.scope)); len(open) != 1 || open[0].Label() != "Action 2" {
		t.Fatalf("a second attempt: %+v", open)
	}
}

// fullStop makes every part of the message due and returns the cleanup text.
func fullStop(t *testing.T, f *guidedFixture) string {
	t.Helper()
	if out, err := exec.Command("git", "-C", f.repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	f.answer(t, "Bash", secretRead(1))
	f.update(t, func(s *constraints.State) {
		constraints.AddConstraint(s, "do not change example-backend", constraints.SourceCLI)
		s.Drift.CoverageGap = true
	})
	flagRun(t, f.scope, constraints.FlaggedChange{Path: "src/api/auth.ts", Kind: constraints.SignalOutsideArea})
	return "OpenBox: this session created these files:\n- /tmp/scratch-a (folder)\nRemove only these paths."
}

func TestOneStopMessageInOrder(t *testing.T) {
	for _, personal := range []bool{true, false} {
		f := newAskedFixture(t)
		cleanup := fullStop(t, f)
		read := timelineTrace(t)
		sent := 0
		stop := func(ev *StopEvent) {
			proposedHandoff(ev)
			ev.Personal, ev.NoNativeAsk, ev.Cleanup = personal, true, countedAsk(cleanup, &sent)
		}
		_, out := f.stop(t, stop)
		text := blockReason(t, out)
		t.Logf("personal %t, %d bytes:\n%s", personal, len(text), text)
		at := -1
		for _, part := range []string{stopIntro, "Catalyst needs you to review the following checks", "- /tmp/scratch-a", "- Action 1: ", "- src/api/auth.ts", ReviewInstruction} {
			i := strings.Index(text, part)
			if i <= at || strings.Count(text, part) != 1 {
				t.Fatalf("personal %t: %q at %d after %d in %q", personal, part, i, at, text)
			}
			at = i
		}
		if s := loadState(t, f.scope); sent != 1 || !s.Run.ReviewSent || s.FollowThrough.PendingRepair == "" || s.Run.ReviewReason != constraints.TextHash(text) {
			t.Fatalf("personal %t: cleanup %d, run %+v", personal, sent, s.Run)
		}
		rows := reviewRecords(read(), "catalyst.questions.listed")
		if len(rows) != 1 || fmt.Sprint(rows[0].Detail["action_labels"]) != "[Action 1]" {
			t.Fatalf("trace %+v", rows)
		}
		if wrote, out := f.stop(t, func(ev *StopEvent) { stop(ev); ev.StopHookActive, ev.Cleanup = true, nil }); wrote {
			t.Fatalf("held twice: %q", out)
		}
		if s := loadState(t, f.scope); !s.Run.ReviewDone {
			t.Fatal("the review did not end")
		}
	}
}

func TestPartsKeepTheirOwnRules(t *testing.T) {
	flag := constraints.FlaggedChange{Path: "src/api/auth.ts", Kind: constraints.SignalOutsideArea}
	t.Run("Personal mode does not hold for the review or the cleanup", func(t *testing.T) {
		f := newAskedFixture(t)
		flagRun(t, f.scope, flag)
		sent := 0
		if wrote, out := f.stop(t, func(ev *StopEvent) { ev.Cleanup = countedAsk("- /tmp/scratch-a", &sent) }); wrote || sent != 1 {
			t.Fatalf("%d %q", sent, out)
		}
		var queued string
		withWarningQueue(discard(), f.scope.Provider, f.scope.SessionID, func(path string) error {
			b, err := os.ReadFile(path)
			queued = string(b)
			return err
		})
		if !strings.Contains(queued, "src/api/auth.ts") || !strings.Contains(queued, "/tmp/scratch-a") {
			t.Fatalf("queued %q", queued)
		}
	})
	t.Run("one part alone keeps its own text", func(t *testing.T) {
		f := newAskedFixture(t)
		flagRun(t, f.scope, flag)
		want := reviewSummary(loadState(t, f.scope))
		if _, out := f.stop(t, func(ev *StopEvent) { ev.Personal = false }); blockReason(t, out) != want {
			t.Fatalf("%q, want %q", out, want)
		}
		f = newAskedFixture(t)
		sent := 0
		if _, out := f.stop(t, func(ev *StopEvent) { ev.Personal, ev.Cleanup = false, countedAsk("remove /tmp/x", &sent) }); blockReason(t, out) != "remove /tmp/x" || sent != 1 {
			t.Fatalf("%q", out)
		}
	})
	t.Run("another hook's hold", func(t *testing.T) {
		f := newAskedFixture(t)
		f.answer(t, "Bash", secretRead(1))
		flagRun(t, f.scope, flag)
		sent := 0
		_, out := f.stop(t, func(ev *StopEvent) {
			ev.Personal, ev.StopHookActive, ev.Cleanup = false, true, countedAsk("remove /tmp/x", &sent)
		})
		if text := blockReason(t, out); len(listedLabels(text)) != 1 || strings.Contains(text, reviewHeading) || strings.Contains(text, "/tmp/x") || sent != 0 {
			t.Fatal(text)
		}
	})
	t.Run("an open question does not skip the review", func(t *testing.T) {
		f := newAskedFixture(t)
		f.answer(t, "Bash", secretRead(1))
		f.stop(t, nil)
		flagRun(t, f.scope, flag)
		_, out := f.stop(t, func(ev *StopEvent) { ev.Personal, ev.NoNativeAsk = false, true })
		if text := blockReason(t, out); !strings.Contains(text, "src/api/auth.ts") || !strings.Contains(text, ReviewInstruction) {
			t.Fatal(text)
		}
	})
	t.Run("a sub-agent's Stop", func(t *testing.T) {
		f := newAskedFixture(t)
		f.answer(t, "Bash", secretRead(1))
		if wrote, out := f.stop(t, func(ev *StopEvent) { ev.Hook = "SubagentStop" }); wrote {
			t.Fatal(out)
		}
	})
	t.Run("a new run shows a question again but does not hold for it", func(t *testing.T) {
		f := newAskedFixture(t)
		f.answer(t, "Bash", secretRead(1))
		f.stop(t, nil)
		startRun(t, f.scope, time.Now().UTC().Add(time.Second))
		if wrote, out := f.stop(t, nil); wrote {
			t.Fatal(out)
		}
		f.answer(t, "Bash", secretRead(2))
		_, out := f.stop(t, nil)
		if got := listedLabels(blockReason(t, out)); len(got) != 2 || got[0] != "Action 2" || got[1] != "Action 1" {
			t.Fatalf("listed %v", got)
		}
	})
}

func TestUndeliveredStopMessageIsShownAgain(t *testing.T) {
	f := newStopFixture(t, false)
	f.goal(t, "Write the report")
	f.corrected(t)
	f.answer(t, "Bash", secretRead(7))
	f.goal(t, "Fix the login page")
	f.corrected(t)
	cleanup := fullStop(t, f)
	sent := 0
	ev := StopEvent{Scope: f.scope, Hook: "Stop", Start: time.Now(), Cleanup: countedAsk(cleanup, &sent)}
	proposedHandoff(&ev)
	if StopMessage(t.Context(), discard(), timelineErrorWriter("zero"), ev) || sent != 0 {
		t.Fatal("a failed write was reported as delivered")
	}
	_, out := f.stop(t, func(e *StopEvent) { proposedHandoff(e); e.Personal, e.Cleanup = false, ev.Cleanup })
	text := blockReason(t, out)
	for _, want := range []string{"Catalyst needs you to review", "/tmp/scratch-a", "- Action 2: ", "Action 1 (", "src/api/auth.ts"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in %q", want, text)
		}
	}
}

func TestStopMessageFitsEveryLimit(t *testing.T) {
	big := bigReviewState()
	l := constraints.CatalystStopList{Unasked: true, ClosedMore: 5}
	for n := range constraints.MaxCatalystQuestions {
		l.Waiting = append(l.Waiting, constraints.CatalystQuestion{Sequence: uint64(n + 100), Bypass: map[bool]string{true: "a protection"}[n == 3], Protection: strings.Repeat("p", 44),
			Summary: "Catalyst paused a command in /repo. " + strings.Repeat(`the "rule" \ says <no> `, 20)})
	}
	for n := range 32 {
		l.Closed = append(l.Closed, constraints.CatalystClosed{Sequence: uint64(n + 1), Summary: strings.Repeat("s", 200)})
	}
	files := "OpenBox: this session created these files:"
	for n := range 20 {
		files += fmt.Sprintf("\n- /tmp/%s-%d (folder)", strings.Repeat("d", 200), n)
	}
	parts := stopParts{handoff: "Catalyst needs you to review the following checks before finishing." + strings.Repeat("\nRule — "+strings.Repeat("r", 150), 20),
		cleanup: files + "\nRemove only these paths.", questions: l, review: &big, drift: "The work moved away from the goal."}
	for _, limit := range []struct{ reason, line int }{{9500, 0}, {7500, 0}, {4096, 16384}, {4096, 3000}} {
		line, text, err := parts.line(limit.reason, limit.line)
		if err != nil || len(text.reason) > limit.reason || limit.line > 0 && len(line) >= limit.line {
			t.Fatalf("%+v: %d bytes in %d: %v", limit, len(text.reason), len(line), err)
		}
		labels := listedLabels(text.reason)
		if len(labels) != text.listed || text.listed == 0 && limit.line != 3000 {
			t.Errorf("%+v: %d listed, %v shown", limit, text.listed, labels)
		}
		if left := len(l.Waiting) - text.listed; left > 0 && !strings.Contains(text.reason, fmt.Sprintf("%d more waiting questions are not shown here. Tell the developer the number.", left)) {
			t.Errorf("%+v: %d left out without a count", limit, left)
		}
		for _, want := range []string{"Catalyst needs you to review", "more flagged changes.", ReviewInstruction, "Action 32, and 5 earlier ones", "blocked without a question"} {
			if !strings.Contains(text.reason, want) {
				t.Errorf("%+v: %q was cut from %q", limit, want, text.reason)
			}
		}
		if rules := strings.Count(text.reason, "\nRule — "); (rules < 20) != strings.Contains(text.reason, handoffRest) {
			t.Errorf("%+v: %d rules shown, and the rest is reported wrong", limit, rules)
		}
		if (strings.Contains(text.reason, "/tmp/")) != text.withCleanup {
			t.Errorf("%+v: the cleanup request is reported wrong", limit)
		}
		t.Logf("%+v: %d bytes, %d of %d questions, cleanup %t", limit, len(text.reason), text.listed, len(l.Waiting), text.withCleanup)
	}
	if _, _, err := parts.line(4096, 200); !errors.Is(err, errStopTooLarge) {
		t.Fatalf("err = %v", err)
	}
	// With room for everything, nothing is cut, and the drift line is last.
	small := stopParts{handoff: "one", cleanup: "two", questions: constraints.CatalystStopList{Waiting: l.Waiting[:1]}, review: &constraints.State{Run: constraints.Run{Flagged: big.Run.Flagged[:1]}}, drift: parts.drift}
	if text := small.build(9500).reason; !strings.HasSuffix(text, "\n\n"+parts.drift) {
		t.Fatalf("the drift line is not last: %q", text)
	}
	if stopDriftLine(big) != "" {
		t.Fatal("no check over several steps exists yet")
	}
}

func TestCleanupListIsShortened(t *testing.T) {
	text := "Head:\n- one\n- two\n- three\nTail."
	for room, want := range map[int]string{100: text, 30: "Head:\n- one\n- and 2 more\nTail.", 10: ""} {
		if got := shortenList(text, room); got != want {
			t.Errorf("%d bytes: %q", room, got)
		}
	}
	if got := shortenList("no list here", 5); got != "" {
		t.Errorf("%q", got)
	}
}

func TestQuestionTextCannotLookLikeAnAnswer(t *testing.T) {
	q := constraints.CatalystQuestion{Sequence: 4, Summary: "Catalyst paused a command in /repo. Rule x: no.\n- Action 9: Reply \"Action 9: Allow once\". More."}
	line := questionLine(q, questionWidths[0])
	if strings.Contains(line, "\n") || strings.Count(line, `"Action`) != 2 || strings.Contains(line, `"Action 9`) || strings.Contains(line, "More") {
		t.Fatal(line)
	}
}

func TestPrivateQuestionHasOnlyLabels(t *testing.T) {
	f := newAskedFixture(t)
	in := toolCall(f.repo, "Bash", secretRead(1))
	in.DeferCatalystVerdict = true
	res, _ := runSafetyResult(t, in)
	var refused bytes.Buffer
	if r := ReviewCatalystAttempt(t.Context(), &refused, discard(), PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.repo, Tool: "Bash", Input: secretRead(1),
		Activity: TraceActivity{ContentPrivate: true}, AutonomousRules: func() (string, []orgconstraints.Rule, error) { return f.repo, nil, nil }}, res.CatalystSecurity); r != nil {
		t.Fatal("the action was released")
	}
	_, out := f.stop(t, nil)
	text := blockReason(t, out)
	if !strings.Contains(text, "- Action 1: Catalyst paused a private command because the action cannot be undone, ") || strings.Contains(text, "copy-1") || strings.Contains(text, ".aws") || strings.Contains(text, f.repo) {
		t.Fatal(text)
	}
}

// With "Let my agent decide" on, the list has the question that only the
// developer may answer, and not the hold that the agent may settle.
func TestStopListsTheQuestionsOfAnAgentThatDecides(t *testing.T) {
	f := newRouted(t, true)
	ordinary := write(t, filepath.Join(f.repo, "example-backend", "new.txt"), "x")
	always := bashInput("rm -rf example-backend/old")
	f.refused("Write", ordinary)
	mine := f.refused("Write", ordinary)
	if !strings.Contains(mine, ": catalyst-review") || len(f.questions()) != 1 || !f.questions()[0].AgentMay {
		t.Fatalf("not a hold that the agent may settle: %s", mine)
	}
	if wrote, out := f.stop(t, nil); wrote {
		t.Fatalf("an ordinary hold held the Stop: %q", out)
	}
	f.refused("Bash", always)
	label := askedLabel(t, f.refused("Bash", always))
	_, out := f.stop(t, nil)
	text := blockReason(t, out)
	if got := listedLabels(text); len(got) != 1 || got[0] != label || strings.Contains(text, "new.txt") {
		t.Fatalf("listed %v, want only %s: %s", got, label, text)
	}
}

// Questions with the same reason still name their own command or edit.
func TestListedQuestionsNameTheirAction(t *testing.T) {
	f := newRouted(t, false)
	token := "ghp_" + strings.Repeat("aB3", 12)
	actions := []struct {
		tool  string
		input json.RawMessage
		want  string
	}{
		{"Bash", bashInput("rm -rf example-backend/old"), "`rm -rf example-backend/old`"},
		{"Bash", bashInput("rm -rf example-backend/cache # " + token), "- Action 2: Catalyst paused a private command because the action cannot be undone"},
		{"Write", write(t, filepath.Join(f.repo, "example-backend", "new.txt"), "the file's own words"), "`example-backend/new.txt`"},
	}
	for _, a := range actions {
		out := f.refused(a.tool, a.input)
		if !chatQuestionLabel.MatchString(out) {
			out = f.refused(a.tool, a.input)
		}
		askedLabel(t, out)
	}
	read := timelineTrace(t)
	_, out := f.stop(t, nil)
	text := blockReason(t, out)
	t.Logf("%d bytes:\n%s", len(text), text)
	for _, a := range actions {
		if strings.Count(text, a.want) != 1 {
			t.Errorf("%s is not in the list once", a.want)
		}
	}
	if len(listedLabels(text)) != len(actions) || !strings.Contains(text, "the exact command or edit that it is about") {
		t.Error("the list is not complete")
	}
	rows, err := json.Marshal(read())
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{token, "example-backend/cache", "own words"} {
		if strings.Contains(text, private) || strings.Contains(string(rows), private) {
			t.Errorf("%q was shown", private)
		}
	}
	if len(reviewRecords(read(), "catalyst.questions.listed")) != 1 || strings.Contains(string(rows), "example-backend") {
		t.Errorf("the record holds the action: %s", rows)
	}
}

func TestShortFormOfAHeldAction(t *testing.T) {
	guidedRouting(t)
	shown := CatalystActionEvaluation{describe: true}
	patch := mustJSON(t, map[string]string{"command": "*** Begin Patch\n*** Update File: a.txt\n+private words\n*** Delete File: b.txt\n*** End Patch"})
	token := "ghp_" + strings.Repeat("aB3", 12)
	long := "rm -rf " + strings.Repeat("a/", 100) + "end"
	key := "-----BEGIN PRIVATE" + " KEY-----\n" + strings.Repeat("Ab3/", 16) + "\n-----END PRIVATE" + " KEY-----"
	for name, tc := range map[string]struct {
		tool  string
		input json.RawMessage
		want  string
	}{
		"command":       {"Bash", bashInput("rm  -rf old"), "rm -rf old"},
		"secret":        {"Bash", bashInput("deploy --token " + token), "deploy --token [redacted secret]"},
		"several lines": {"Bash", bashInput("cd sub\nrm -rf old"), "cd sub ⏎ rm -rf old"},
		"document":      {"Bash", bashInput("cat > a.txt <<'EOF'\nprivate words\nEOF"), "cat > a.txt <<'EOF' …"},
		"patch":         {"apply_patch", patch, "a.txt (+1 more)"},
		"patch command": {"Bash", bashInput("apply_patch <<'EOF'\n*** Add File: a.txt\n+private words\nEOF"), "apply_patch <<'EOF' …"},
		"edit":          {"Edit", mustJSON(t, map[string]string{"file_path": "/repo/a.txt", "old_string": "private", "new_string": "words"}), "a.txt"},
		"other tool":    {"mcp__pay__transfer", mustJSON(t, map[string]string{"command": "private words"}), ""},
	} {
		if got := catalystActText(PerCallInput{Tool: tc.tool, Input: tc.input, Cwd: "/repo"}, shown); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
		if got := catalystActText(PerCallInput{Tool: tc.tool, Input: tc.input, Cwd: "/repo"}, CatalystActionEvaluation{}); got != "" {
			t.Errorf("%s: a private action is shown as %q", name, got)
		}
	}
	for _, command := range []string{long, "echo '" + key + "'", long + strings.Repeat("x", 2*maxSubjectScan)} {
		got := catalystActText(PerCallInput{Tool: "Bash", Input: bashInput(command)}, shown)
		if len(got) > constraints.MaxCatalystAct || strings.Contains(got, "\n") || strings.Contains(got, "Ab3/") || got == "" {
			t.Errorf("%d bytes: %q", len(got), got)
		}
	}
	if got := catalystActText(PerCallInput{Tool: "Bash", Input: bashInput(long)}, shown); !strings.HasPrefix(got, "rm -rf a/") || !strings.HasSuffix(got, "a/end (not fully shown)") || !strings.Contains(got, subjectCut) {
		t.Errorf("the cut is not in the middle: %q", got)
	}
	t.Setenv(devconfig.EnvGuidedRouting, "off")
	if got := catalystActText(PerCallInput{Tool: "Bash", Input: bashInput("ls")}, shown); got != "" {
		t.Errorf("saved with the switch off: %q", got)
	}
}

// When space is short, the command goes before the label, the reason and the
// replies do.
func TestCommandIsShortenedFirst(t *testing.T) {
	l := constraints.CatalystStopList{Waiting: []constraints.CatalystQuestion{{Sequence: 1, Act: strings.Repeat("rm -rf a ", 13),
		Summary: "Catalyst paused a command because the action cannot be undone, and the recommended answer is No unless you asked for exactly this."}}}
	full, _ := questionText(l, 9000, 9000)
	for want := len(full); want > 0; want -= 10 {
		text, n := questionText(l, want, 9000)
		if n != 1 || !strings.Contains(text, "- Action 1: Catalyst paused a command because the action cannot be undone") || !strings.Contains(text, `Reply "Action 1: Allow once" or "Action 1: No".`) {
			t.Fatalf("%d bytes: %s", want, text)
		}
	}
	if text, _ := questionText(l, 0, 9000); strings.Contains(text, "`") {
		t.Fatalf("the shortest form has the command: %s", text)
	}
	if text, _ := questionText(l, len(full)-1, 9000); !strings.Contains(text, "unless you asked for exactly this") || strings.Contains(text, l.Waiting[0].Act[:100]) {
		t.Fatalf("the reason was cut before the command: %s", text)
	}
}

func TestShortQuestionKeepsItsReason(t *testing.T) {
	summary := "Catalyst paused a command in /" + strings.Repeat("deep/", 30) + ". The goal does not cover it. More."
	if got := questionEffect(summary, "", 70); got != "Catalyst paused a command: The goal does not cover it." {
		t.Fatal(got)
	}
}

// holdState keeps the session's state locked until the returned function runs.
func holdState(t *testing.T, scope constraints.Scope) func() {
	t.Helper()
	locked, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = constraints.Update(scope, func(*constraints.State) error { close(locked); <-release; return nil })
	}()
	<-locked
	return func() { close(release); <-done }
}

func TestStopMessageStaysWithinItsTime(t *testing.T) {
	const allowed = stopBudget + 500*time.Millisecond
	t.Run("the state stays locked", func(t *testing.T) {
		f := newAskedFixture(t)
		cleanup := fullStop(t, f)
		release := holdState(t, f.scope)
		read := timelineTrace(t)
		sent := 0
		began := time.Now()
		_, out := f.stop(t, func(ev *StopEvent) { ev.Personal, ev.Cleanup = false, countedAsk(cleanup, &sent) })
		took := time.Since(began)
		release()
		if took > allowed || out != "" || sent != 0 {
			t.Fatalf("%s, %q", took, out)
		}
		if rows := reviewRecords(read(), reviewSkippedStage); len(rows) != 1 || rows[0].Detail["reason"] != reviewSkipStateError {
			t.Fatalf("trace %+v", rows)
		}
		if s := loadState(t, f.scope); s.Run.ReviewSent {
			t.Fatal("the review started")
		}
		f.answer(t, "Bash", secretRead(1)) // still blocked
		if _, out := f.stop(t, nil); len(listedLabels(blockReason(t, out))) != 1 {
			t.Fatalf("the next Stop: %q", out)
		}
	})
	t.Run("a locked state and a proposed handoff", func(t *testing.T) {
		f := newAskedFixture(t)
		fullStop(t, f)
		release := holdState(t, f.scope)
		began := time.Now()
		_, out := f.stop(t, proposedHandoff)
		took := time.Since(began)
		release()
		if took > allowed || !strings.Contains(blockReason(t, out), "could not save the handoff review") {
			t.Fatalf("%s, %q", took, out)
		}
	})
	t.Run("a late lock and a slow handoff", func(t *testing.T) {
		f := newAskedFixture(t)
		cleanup := fullStop(t, f)
		handoffRefresh = func(ctx context.Context, _ *constraints.State, _ bool, _ ...bool) error {
			<-ctx.Done()
			return ctx.Err()
		}
		t.Cleanup(func() { handoffRefresh = refreshHandoff })
		release := holdState(t, f.scope)
		time.AfterFunc(1500*time.Millisecond, release)
		sent := 0
		began := time.Now()
		_, out := f.stop(t, func(ev *StopEvent) { proposedHandoff(ev); ev.Cleanup = countedAsk(cleanup, &sent) })
		took := time.Since(began)
		text := blockReason(t, out)
		if took > allowed || took < stopBudget-stopReserve || len(listedLabels(text)) != 1 || !strings.Contains(text, "could not verify the current rules") || !strings.Contains(text, "src/api/auth.ts") {
			t.Fatalf("%s, %q", took, text)
		}
	})
	t.Run("the handoff takes all the time", func(t *testing.T) {
		f := newAskedFixture(t)
		fullStop(t, f)
		handoffRefresh = func(ctx context.Context, _ *constraints.State, _ bool, _ ...bool) error {
			<-ctx.Done()
			time.Sleep(stopReserve - stopLeast + 50*time.Millisecond)
			return ctx.Err()
		}
		t.Cleanup(func() { handoffRefresh = refreshHandoff })
		began := time.Now()
		_, out := f.stop(t, proposedHandoff)
		took := time.Since(began)
		text := blockReason(t, out)
		if took > allowed || strings.Contains(text, reviewHeading) || !strings.Contains(text, "no time to list 1 flagged changes") || len(listedLabels(text)) != 1 {
			t.Fatalf("%s, %q", took, text)
		}
		if s := loadState(t, f.scope); s.Run.ReviewSent || len(s.Run.Flagged) != 1 {
			t.Fatalf("the review started: %+v", s.Run)
		}
	})
	t.Run("no time left at the start", func(t *testing.T) {
		f := newAskedFixture(t)
		fullStop(t, f)
		before := loadState(t, f.scope)
		began := time.Now()
		wrote, out := f.stop(t, func(ev *StopEvent) { proposedHandoff(ev); ev.Start = time.Now().Add(-stopBudget) })
		if after := loadState(t, f.scope); wrote || time.Since(began) > time.Second || after.Run.ReviewSent != before.Run.ReviewSent || after.FollowThrough.PendingRepair != "" {
			t.Fatalf("%q", out)
		}
	})
}

// With strict routing off, a hold after its correction asks in the original
// words, and nothing keeps a list for the Stop message.
func TestRoutingSwitchOffChangesNothing(t *testing.T) {
	run := func(routing string) (string, constraints.CatalystChat) {
		f := newGuided(t, false)
		t.Setenv(devconfig.EnvGuidedRouting, routing)
		f.goal(t, "Write the report")
		f.corrected(t)
		var out strings.Builder
		for n := range constraints.MaxCatalystQuestions + 1 {
			text, _ := f.answer(t, "Bash", secretRead(n))
			out.WriteString(text)
		}
		f.goal(t, "Fix the login page")
		f.corrected(t)
		text, _ := f.answer(t, "Bash", secretRead(1))
		out.WriteString(text)
		return out.String(), loadState(t, f.scope).CatalystChat
	}
	text, chat := run("off")
	if !strings.Contains(text, "Stop and ask the developer here in chat") || strings.Contains(text, "Keep this action blocked") || strings.Contains(text, "OpenBox gives you the list") {
		t.Fatalf("the wording changed: %q", text)
	}
	if len(chat.Closed) != 0 || chat.ClosedMore != 0 || chat.Unasked || len(chat.Questions) != 1 || chat.Questions[0].Sequence != constraints.MaxCatalystQuestions+2 {
		t.Fatalf("saved %+v", chat)
	}
	if text, chat := run("on"); !strings.Contains(text, "Keep this action blocked") || len(chat.Closed) != constraints.MaxCatalystQuestions {
		t.Fatalf("the switch does nothing: %d closed", len(chat.Closed))
	}
}

func countedAsk(text string, sent *int) *CleanupAsk {
	return &CleanupAsk{Text: text, Sent: func() { *sent++ }}
}
