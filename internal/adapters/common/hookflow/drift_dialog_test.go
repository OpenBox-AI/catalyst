package hookflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestChatApprovalWithoutVisibleReviewID(t *testing.T) {
	root, scope := fileBudgetSession(t, "phone-approval", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/a.ts")
	before, _ := constraints.Load(scope)
	question := driftChatQuestion(before, constraints.PendingDriftQuestions(before)[0])
	if dialogReviewID.MatchString(question) {
		t.Fatal("opaque review ID exposed")
	}
	input, _ := json.Marshal(map[string]any{"questions": []any{map[string]any{"title": question, "options": []string{"Allow once", "No"}}}})
	var out bytes.Buffer
	logger := log.New(io.Discard, "", 0)
	result := LocalGate(t.Context(), &out, logger, denyContract{}, scope, root, "request_user_input_async", input, "phone-call")
	if result.Handled {
		t.Fatalf("question tool blocked: %s", &out)
	}
	issued, _ := constraints.Load(scope)
	if len(issued.Drift.Dialogs) != 1 || len(issued.Drift.Receipts) != 0 {
		t.Fatal("question did not bind independently of approval")
	}
	prompt := dialogPrompt(t, `["request_user_input_async","phone-call",0]`, question, "Allow once")
	out.Reset()
	resolveNaturalDrift(t.Context(), &out, logger, scope, "phone-answer", prompt, true, nil)
	after, _ := constraints.Load(scope)
	if len(after.Drift.Receipts) != 1 {
		t.Fatalf("phone answer failed: %s", &out)
	}
	if r, output := driftWrite(t, scope, root, "src/api/a.ts", "phone-retry"); r.Handled {
		t.Fatalf("approved retry blocked: %s", output)
	} else {
		refuseBudgetFixtureWrite(r)
	}
	out.Reset()
	resolveNaturalDrift(t.Context(), &out, logger, scope, "phone-answer", prompt, true, nil)
	if !strings.Contains(out.String(), "already recorded") {
		t.Fatalf("reply replay: %s", &out)
	}
	// The approval holds for this exact call for the rest of the session;
	// one changed argument is asked again.
	if r, output := driftWrite(t, scope, root, "src/api/a.ts", "phone-second"); r.Handled {
		t.Fatalf("the identical call was asked again: %s", output)
	} else {
		refuseBudgetFixtureWrite(r)
	}
	if r, output := driftWriteContent(t, scope, root, "src/api/a.ts", "changed", "phone-changed"); !r.Handled {
		t.Fatalf("a changed call reused the approval: %s", output)
	}
}

// The fallback question no longer quotes the goal, so the chat message must
// still name it: DriftExplanation follows the question and carries it.
func TestChatDriftQuestionStillNamesTheGoal(t *testing.T) {
	root, scope := fileBudgetSession(t, "chat-goal", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/a.ts")
	s, _ := constraints.Load(scope)
	question := driftChatQuestion(s, constraints.PendingDriftQuestions(s)[0])
	for _, want := range []string{"Editing src/api/a.ts takes this task past the number of files", "Original goal (recorded): update the login page"} {
		if !strings.Contains(question, want) {
			t.Errorf("chat question lacks %q:\n%s", want, question)
		}
	}
	if strings.Contains(question, constraints.SignalOutsideArea) {
		t.Errorf("chat question carries the signal code:\n%s", question)
	}
}

func TestChatActionLabelWithoutQuestionTool(t *testing.T) {
	root, scope := fileBudgetSession(t, "plain-chat", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/a.ts")
	s, _ := constraints.Load(scope)
	p := constraints.PendingDriftQuestions(s)[0]
	for range 2 {
		var out bytes.Buffer
		resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "plain-answer", fmt.Sprintf("Action %d: Allow once", p.Sequence), true, nil)
		s, _ = constraints.Load(scope)
		if len(s.Drift.Receipts) != 1 {
			t.Fatalf("plain chat did not resolve exactly once: %s", &out)
		}
	}
	if r, out := driftWrite(t, scope, root, "src/api/a.ts", "plain-retry"); r.Handled {
		t.Fatalf("plain chat retry blocked: %s", out)
	}
}

func TestChatQuestionDoesNotRebindAfterEarlierActionResolves(t *testing.T) {
	root, scope := fileBudgetSession(t, "stable-chat-label", devconfig.LocalActionBlock)
	for _, path := range []string{"src/api/a.ts", "src/billing/b.ts", "src/other/c.ts"} {
		untilAsked(t, scope, root, path)
	}
	// Identical descriptions reproduce opaque commands whose output paths are unknown.
	_, err := constraints.Update(scope, func(s *constraints.State) error {
		for i := range s.Drift.PendingQuestions {
			s.Drift.PendingQuestions[i].Question = "Review the pending action"
			s.Drift.PendingQuestions[i].Result.Signals = nil
			s.Drift.PendingQuestions[i].Result.Unavailable = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := constraints.Load(scope)
	q := constraints.PendingDriftQuestions(s)
	title := driftChatQuestion(s, q[1])
	_, err = applyDriftReplies(t.Context(), scope, []constraints.DriftReply{{SessionID: scope.SessionID, QuestionID: q[0].ID, ExplicitID: true, GoalRevision: s.EffectiveGoal().Revision, Form: constraints.DriftAckOnce, EventID: "earlier"}})
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]any{"questions": []any{map[string]string{"title": title}}})
	if err := recordDriftDialog(t.Context(), scope, "request_user_input_async", input, "stable-call"); err != nil {
		t.Fatal(err)
	}
	s, _ = constraints.Load(scope)
	if len(s.Drift.Dialogs) != 1 || s.Drift.Dialogs[0].QuestionID != q[1].ID {
		t.Fatal("question rebound to another action")
	}
}

func TestChatApprovalRejectsChangedQuestionOrIdentity(t *testing.T) {
	for _, kind := range []string{"text", "call", "revision", "untrusted", "missing event"} {
		t.Run(kind, func(t *testing.T) {
			root, scope := fileBudgetSession(t, "chat-integrity", devconfig.LocalActionBlock)
			untilAsked(t, scope, root, "src/api/a.ts")
			s, _ := constraints.Load(scope)
			question := driftChatQuestion(s, constraints.PendingDriftQuestions(s)[0])
			input, _ := json.Marshal(map[string]any{"questions": []any{map[string]string{"title": question}}})
			if err := recordDriftDialog(t.Context(), scope, "request_user_input_async", input, "issued"); err != nil {
				t.Fatal(err)
			}
			call, event, trusted := "issued", "answer-turn", true
			switch kind {
			case "text":
				question += " different action"
			case "call":
				call = "forged"
			case "revision":
				_, err := constraints.Update(scope, func(s *constraints.State) error { s.Extracted.Goal.Revision++; return nil })
				if err != nil {
					t.Fatal(err)
				}
			case "untrusted":
				trusted = false
			case "missing event":
				event = ""
			}
			item, _ := json.Marshal([]any{"request_user_input_async", call, 0})
			prompt := dialogPrompt(t, string(item), question, "Allow once")
			var out bytes.Buffer
			resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, event, prompt, trusted, nil)
			after, _ := constraints.Load(scope)
			if len(after.Drift.Receipts) != 0 {
				t.Fatalf("invalid answer granted approval: %s", &out)
			}
		})
	}
}

// With more open questions than the hints list, the newest comes first: the
// pause the developer is looking at is always one of the choices offered.
func TestPendingDriftChatHintsOfferTheNewestFirst(t *testing.T) {
	goalEnv(t, true)
	root := constraints.Canonical(t.TempDir())
	scope := testScope(t, "hints-newest-first", root)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Fix the login page")
		for i := 1; i <= 5; i++ {
			r := constraints.DecideDrift(*s, nil, constraints.DriftConfig{}, fmt.Sprintf("action-%d", i), constraints.Attempt{})
			r.Active, r.Unavailable = true, true
			if constraints.CommitDrift(s, r, true, fmt.Sprintf("Question %d", i), time.Now()) == nil {
				return fmt.Errorf("question %d was not opened", i)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	hints := pendingDriftChatHints(scope)
	newest, next, third := strings.Index(hints, "Action 5:"), strings.Index(hints, "Action 4:"), strings.Index(hints, "Action 3:")
	if newest < 0 || next < newest || third < next {
		t.Fatalf("the hints do not offer the newest three, newest first:\n%s", hints)
	}
	if strings.Contains(hints, "Action 1:") || strings.Contains(hints, "Action 2:") {
		t.Fatalf("the hints offer more than three, or the oldest:\n%s", hints)
	}
}
