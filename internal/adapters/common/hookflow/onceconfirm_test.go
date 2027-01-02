package hookflow

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// An ordinary held action is released by the developer's reply alone, also
// where the machine has a system prompt: nothing else interrupts them, and
// they can answer from a phone. Only a hard block asks there.
func TestOrdinaryAllowOnceNeedsNoSystemPrompt(t *testing.T) {
	for _, reply := range []string{"label", "yes"} {
		t.Run(reply, func(t *testing.T) {
			f := newChatHold(t)
			started := hardBlockConfirmer(t)
			in := f.edit(t, "ordinary")
			label := f.held(t, in)
			prompt := reply
			if reply == "label" {
				prompt = label + ": Allow once"
			}
			if _, line := developerPrompt(t, f.scope, prompt, "typed"); !strings.Contains(line, "recorded the developer's Allow once") || len(*started) != 0 {
				t.Fatalf("reply = %q, confirmations %v", line, *started)
			}
			if r, _ := f.review(t, in); r == nil {
				t.Fatal("the reply did not release the action")
			}
			if r, _ := f.review(t, in); r != nil {
				t.Fatal("one reply released two attempts")
			}
		})
	}
}

func TestSafetyAllowOnceNeedsNoSystemPrompt(t *testing.T) {
	f := newReplyFixture(t)
	id := pendingSafetyBlock(t, "sess-local")
	started := hardBlockConfirmer(t)
	handled, out := f.route(t, "allow "+id+" once")
	if !handled || !strings.Contains(out, "is allowed for this exact call") || len(*started) != 0 {
		t.Fatalf("reply = %v %q, confirmations %v", handled, out, *started)
	}
}

// A decline of one hard block is no decline of the next one that the
// developer answers with the same words.
func TestDeclineSticksToTheQuestionNotTheWord(t *testing.T) {
	scope := constraints.Scope{Provider: "claude-code", SessionID: "s"}
	ask := func(question string) ConfirmRequest {
		return ConfirmRequest{Kind: ConfirmCatalyst, Scope: scope, Prompt: "Action 1: Allow once",
			Catalyst: []CatalystConfirmAnswer{{QuestionID: question, Form: constraints.CatalystOnce}}}
	}
	if ask("one").Key() == ask("two").Key() || ask("one").Key() != ask("one").Key() {
		t.Error("an attempt is not named by its question")
	}
}

// A script the agent runs cannot answer a safety block either.
func TestRouteReplyRefusesAScriptUnderAnAgent(t *testing.T) {
	f := newReplyFixture(t)
	id := pendingSafetyBlock(t, "sess-local")
	defer SetSessionProbeForTest(map[string]string{claudeAttended: "1"}, "python3", "zsh", "claude", "login")()
	handled, out := f.route(t, "allow "+id+" once")
	if !handled || !strings.Contains(out, "nothing was recorded") || strings.Contains(out, "is allowed") {
		t.Fatalf("reply = %v %q", handled, out)
	}
}
