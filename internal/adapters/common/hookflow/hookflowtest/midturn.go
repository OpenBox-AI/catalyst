package hookflowtest

import (
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// MidTurnInstruction is what the developer types while the agent works.
const MidTurnInstruction = "Do not touch config.yaml."

// MidTurnPrompts submits an adapter's prompts that all carry one turn id: the
// request, an instruction typed while the agent works, each of them delivered
// again, approval replies, and the messages that notes lists, which the tool
// delivers for someone else. Only the developer's two messages may wait to be
// read for the goal and rules, each once.
func MidTurnPrompts(t *testing.T, submit func(prompt string), load func() constraints.State, notes ...string) {
	t.Helper()
	const request = "Rework the login page."
	waiting := func(step string, want ...string) {
		t.Helper()
		s := load()
		if s.PendingExtraction == nil || s.PromptRevision != len(want) || !slices.Equal(s.PendingExtraction.Prompts, want) {
			t.Fatalf("%s: revision %d, waiting %+v, want %q", step, s.PromptRevision, s.PendingExtraction, want)
		}
	}
	submit(request)
	waiting("the request", request)
	submit(request)
	waiting("the request delivered again", request)
	submit(MidTurnInstruction)
	waiting("an instruction in the same turn", request, MidTurnInstruction)
	for _, again := range []string{MidTurnInstruction, request} {
		submit(again)
		waiting("a message delivered again", request, MidTurnInstruction)
	}
	for _, reply := range []string{"Action 3: Allow once", "Action 3: No", "Action 3: Wrong", "Action 3: Allow once, Action 4: No", "Allow once", "yes", "no"} {
		submit(reply)
		waiting("the reply "+reply, request, MidTurnInstruction)
	}
	for _, note := range notes {
		submit(note)
		waiting("a delivered message", request, MidTurnInstruction)
	}
}
