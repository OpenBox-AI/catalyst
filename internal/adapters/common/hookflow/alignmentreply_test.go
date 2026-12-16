package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestNaturalDriftShortReplies(t *testing.T) {
	for _, tc := range []struct{ prompt, form string }{
		{"Allow once", constraints.DriftAckOnce},
		{"yes, allow this edit once and continue.", constraints.DriftAckOnce},
		{"No", constraints.DriftAckDecline},
		{"yes", ""},
		{"Allow once, but do not change billing", ""},
		{"The log says: Allow once", ""},
	} {
		_, got, _ := parseNaturalDrift(tc.prompt)
		if got != tc.form {
			t.Errorf("%q: got %q, want %q", tc.prompt, got, tc.form)
		}
	}
}

func TestDriftReplyTransitions(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	for _, tc := range []struct {
		name, prompt, decision, scope string
		allow, changed, unresolved    bool
	}{
		{"once", "Allow once", "", "", true, false, false},
		{"natural once", "Go ahead with just this edit; leave the overall goal alone", "once", "", true, false, false},
		{"wrong", "That is already in phase 1 of my plan", "wrong", "", true, false, false},
		{"task", "Yes, include that work, but keep src/billing/ unchanged", "task", "include src/api/auth.ts in this task. Keep src/billing/ unchanged", true, true, false},
		{"decline", "No, stick to the original goal", "decline", "", false, false, false},
		{"ambiguous", "Maybe, if necessary", "ambiguous", "", false, false, true},
		{"bare yes", "yes", "", "", false, false, true},
		{"unavailable", "This matches the intended work described earlier", "error", "", false, false, true},
		{"invalid scope", "Include the other work", "task", "include ../outside/ in this task", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, scope := fileBudgetSession(t, "reply-transition", devconfig.LocalActionBlock)
			untilAsked(t, scope, root, "src/api/auth.ts")
			before, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			question := constraints.PendingDriftQuestions(before)[0]
			client := &lms.Client{Respond: func(ctx context.Context, req lms.Request) (lms.Result, error) {
				if req.Op != lms.OpDriftReply {
					t.Fatalf("unexpected operation %s", req.Op)
				}
				if tc.decision == "error" {
					return nil, errors.New("inference unavailable")
				}
				id := question.ID
				if tc.decision == "ambiguous" {
					id = ""
				}
				return json.Marshal(lms.DriftReplyResult{Decision: tc.decision, QuestionID: id, Scope: tc.scope})
			}}
			var out bytes.Buffer
			if !resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "answer-turn", tc.prompt, true, client) {
				t.Fatal("reply not handled")
			}
			if strings.Contains(out.String(), `"decision":"block"`) || !strings.Contains(out.String(), "additionalContext") {
				t.Fatalf("reply swallowed: %s", &out)
			}
			after, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			if (len(constraints.PendingDriftQuestions(after)) > 0) != tc.unresolved {
				t.Fatalf("pending: %+v", after.Drift)
			}
			if (after.EffectiveGoal().Revision != before.EffectiveGoal().Revision) != tc.changed {
				t.Fatalf("unexpected goal change: %+v", after.EffectiveGoal())
			}
			if after.PendingExtraction != nil {
				t.Fatal("confirmation queued as new intent")
			}
			if tc.changed {
				if !strings.Contains(after.EffectiveGoal().Text, before.EffectiveGoal().Text) || len(after.EffectiveGoal().NonGoals) != 1 {
					t.Fatalf("lost goal/restriction: %+v", after.EffectiveGoal())
				}
				if len(after.Accepted.Constraints) != 1 {
					t.Fatal("restriction was not enforced")
				}
			}
			if !tc.unresolved {
				out.Reset()
				if !resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "answer-turn", tc.prompt, true, client) || !strings.Contains(out.String(), "already recorded") {
					t.Fatalf("reply replay: %s", &out)
				}
			}
			r, _ := driftWrite(t, scope, root, "src/api/auth.ts", "approved-retry")
			if r.Handled == tc.allow {
				t.Fatalf("retry denied=%v want allowed=%v", r.Handled, tc.allow)
			}
			if tc.name == "once" || tc.name == "natural once" {
				refuseBudgetFixtureWrite(r)
				// The answer holds for this exact call for the rest of the
				// session; one changed argument is asked again.
				if r, out := driftWrite(t, scope, root, "src/api/auth.ts", "another-attempt"); r.Handled {
					t.Fatalf("the identical call was asked again: %s", out)
				} else {
					refuseBudgetFixtureWrite(r)
				}
				if r, out := driftWriteContent(t, scope, root, "src/api/auth.ts", "changed", "changed-attempt"); !r.Handled {
					t.Fatalf("a changed call reused the once approval: %s", out)
				}
			}
		})
	}
}

func TestDriftReplyRequiresCurrentIdentity(t *testing.T) {
	root, scope := fileBudgetSession(t, "reply-identity", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/auth.ts")
	for _, tc := range []struct {
		event   string
		trusted bool
	}{{"", true}, {"turn", false}} {
		var out bytes.Buffer
		resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, tc.event, "Allow once", tc.trusted, nil)
		state, _ := constraints.Load(scope)
		if len(state.Drift.Receipts) != 0 || len(constraints.PendingDriftQuestions(state)) != 1 {
			t.Fatal("untrusted reply authorized the action")
		}
	}
}

func TestLegacyDriftReplyRequiresCurrentIdentity(t *testing.T) {
	for _, form := range []string{constraints.DriftAckOnce, constraints.DriftAckException, constraints.DriftAckWrong, constraints.DriftAckTask, constraints.DriftAckDecline} {
		for _, identity := range []struct {
			name, event string
			trusted     bool
		}{
			{"assistant", "assistant-turn", false},
			{"tool", "tool-event", false},
			{"missing-event", "", true},
		} {
			t.Run(form+"/"+identity.name, func(t *testing.T) {
				root, scope := fileBudgetSession(t, "legacy-identity", devconfig.LocalActionBlock)
				untilAsked(t, scope, root, "src/api/auth.ts")
				before, err := constraints.Load(scope)
				if err != nil {
					t.Fatal(err)
				}
				prompt := "ack drift " + constraints.PendingDriftQuestions(before)[0].ID + " " + form + " include the API work"
				var out bytes.Buffer
				if !resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, identity.event, prompt, identity.trusted, nil) {
					t.Fatal("legacy answer was not handled")
				}
				after, err := constraints.Load(scope)
				if err != nil {
					t.Fatal(err)
				}
				beforeJSON, _ := json.Marshal(before)
				afterJSON, _ := json.Marshal(after)
				if !bytes.Equal(beforeJSON, afterJSON) {
					t.Fatal("unverified legacy answer changed session state")
				}
				if !strings.Contains(out.String(), "verified developer origin and turn identity") {
					t.Fatalf("missing identity feedback: %s", &out)
				}
			})
		}
	}
}

func TestVerifiedLegacyDriftReplyAndUntrustedReplay(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	for _, form := range []string{constraints.DriftAckOnce, constraints.DriftAckException, constraints.DriftAckWrong, constraints.DriftAckTask, constraints.DriftAckDecline} {
		t.Run(form, func(t *testing.T) {
			root, scope := fileBudgetSession(t, "legacy-verified", devconfig.LocalActionBlock)
			untilAsked(t, scope, root, "src/api/auth.ts")
			before, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			prompt := "ack drift " + constraints.PendingDriftQuestions(before)[0].ID + " " + form + " include the API work"
			var out bytes.Buffer
			if !resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "developer-answer", prompt, true, nil) {
				t.Fatal("verified legacy answer was not handled")
			}
			answered, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			if len(answered.Drift.Receipts) != 1 || answered.Drift.Receipts[0].Form != form || len(constraints.PendingDriftQuestions(answered)) != 0 {
				t.Fatalf("verified legacy answer was not applied: %s", &out)
			}
			out.Reset()
			resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "developer-answer", prompt, false, nil)
			after, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			answeredJSON, _ := json.Marshal(answered)
			afterJSON, _ := json.Marshal(after)
			if !bytes.Equal(answeredJSON, afterJSON) || !strings.Contains(out.String(), "verified developer origin and turn identity") {
				t.Fatalf("untrusted replay used an existing receipt: %s", &out)
			}
		})
	}
}

func TestLegacyDriftHelpAndMalformedRepliesDoNotAuthorize(t *testing.T) {
	_, scope := driftSession(t, "legacy-help", devconfig.LocalActionBlock)
	before, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"help", "ack drift", "ack drift once", "What does Allow once mean?", "Review the API"} {
		var out bytes.Buffer
		if resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "", prompt, false, nil) {
			t.Fatalf("non-authorizing prompt was consumed: %q", prompt)
		}
	}
	after, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	beforeJSON, _ := json.Marshal(before)
	afterJSON, _ := json.Marshal(after)
	if !bytes.Equal(beforeJSON, afterJSON) {
		t.Fatal("help or malformed reply changed session state")
	}
}

// A question left open from an earlier run is not what a later free-text
// prompt answers: the prompt goes on as the developer's next request, the
// interpreter is never shown the old question, and the question stays open
// until a reply names it. A bare "Allow once" is such a prompt too: it
// answers only a question asked in this run, even when the earlier one is
// the only one open.
func TestFreeTextReplyNeverAnswersAnEarlierRunsQuestion(t *testing.T) {
	root, scope := fileBudgetSession(t, "reply-earlier-run", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/auth.ts")
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.StartRun(s, "now update the README")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	asked := 0
	client := &lms.Client{Respond: func(context.Context, lms.Request) (lms.Result, error) {
		asked++
		return json.Marshal(lms.DriftReplyResult{Decision: "once"})
	}}
	var out bytes.Buffer
	if resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "later-turn", "Go ahead with that edit please", true, client) {
		t.Fatalf("a later free-text prompt was consumed as an answer: %s", &out)
	}
	if asked != 0 {
		t.Fatal("the interpreter was shown an earlier run's question")
	}
	out.Reset()
	if !resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "later-turn-2", "Allow once", true, client) ||
		!strings.Contains(out.String(), "needs a choice for a specific action") {
		t.Fatalf("an unreferenced short answer was not refused for the earlier question: %s", &out)
	}
	after, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(constraints.PendingDriftQuestions(after)) != 1 {
		t.Fatalf("the earlier question was answered or dropped: %+v", after.Drift)
	}
	if r, _ := driftWrite(t, scope, root, "src/api/auth.ts", "retry-after-later-prompt"); !r.Handled {
		t.Fatal("the earlier action was let through without the developer naming it")
	}
}

// With two questions open, a bare "Allow once" answers neither: the reply
// names each open action by its label, and both stay held.
func TestBareReplyWithTwoQuestionsOpenNamesBoth(t *testing.T) {
	root, scope := fileBudgetSession(t, "reply-two-open", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/auth.ts")
	untilAsked(t, scope, root, "src/billing/invoice.ts")
	state, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	open := constraints.PendingDriftQuestions(state)
	if len(open) != 2 {
		t.Fatalf("open questions = %d, want 2", len(open))
	}
	var out bytes.Buffer
	if !resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "bare-turn", "Allow once", true, nil) {
		t.Fatal("the bare reply was not answered")
	}
	for _, p := range open {
		if label := fmt.Sprintf("Action %d", p.Sequence); !strings.Contains(out.String(), label+" (") {
			t.Fatalf("the reply does not name %s: %s", label, &out)
		}
	}
	after, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(constraints.PendingDriftQuestions(after)) != 2 {
		t.Fatalf("an ambiguous reply answered a question: %+v", after.Drift)
	}
	for i, rel := range []string{"src/api/auth.ts", "src/billing/invoice.ts"} {
		if r, _ := driftWrite(t, scope, root, rel, fmt.Sprintf("retry-%d", i)); !r.Handled {
			t.Fatalf("%s was let through by an ambiguous reply", rel)
		}
	}
}
