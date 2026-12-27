package hookflow

import (
	"strconv"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

const continueElsewhere = "CONTINUE ELSEWHERE."

func offersNoReply(t *testing.T, out string) {
	t.Helper()
	for _, offer := range []string{"Action 1", "request_user_input_async", "The question is saved", "Catalyst asks the developer then", "the test prompt"} {
		if strings.Contains(out, offer) {
			t.Errorf("offers %q: %s", offer, out)
		}
	}
	if !strings.Contains(out, continueElsewhere) {
		t.Errorf("no way to continue: %s", out)
	}
}

// Only the agent can release a hold in a session whose file keeps no
// question, and only a hold that is the agent's to settle. The developer's
// answer has no effect there, so no refusal offers it.
func TestHoldInASessionThatKeepsNoQuestions(t *testing.T) {
	for _, tc := range []struct {
		name, guided, command string
		autonomous, agentMay  bool
	}{
		{"guided, developer decides", "on", "echo x > example-backend/new.txt", false, false},
		{"guided, developer decides, always asked", "on", "rm -rf example-backend/old", false, false},
		{"guided, agent decides", "on", "echo x > example-backend/new.txt", true, true},
		{"guided, agent decides, always asked", "on", "rm -rf example-backend/old", true, false},
		{"developer decides", "off", "echo x > example-backend/new.txt", false, false},
		{"agent decides", "off", "echo x > example-backend/new.txt", true, true},
		{"agent decides, delete", "off", "rm -rf example-backend/old", true, true},
	} {
		for _, agent := range []string{"", "child"} {
			t.Run(tc.name+"/"+strconv.Quote(agent), func(t *testing.T) {
				f := newRouted(t, tc.autonomous)
				t.Setenv(devconfig.EnvGuidedRouting, tc.guided)
				f.file("example-backend/old/a.txt", "x")
				f.scope.RuleDecisionsOnly = true
				f.agent, f.elsewhere = agent, continueElsewhere
				input := bashInput(tc.command)
				out := f.refused("Bash", input)
				offersNoReply(t, out)
				if strings.Contains(out, ": catalyst-review F-") != tc.agentMay || strings.Contains(out, "nobody can release this action here") == tc.agentMay {
					t.Fatalf("the agent may release it: %t, told: %s", tc.agentMay, out)
				}
				replyInChat(t, f.scope, "Action 1: Allow once")
				if said := f.approveAsAgent(out); strings.Contains(said, "recorded Proceed once") != tc.agentMay {
					t.Fatalf("the agent's answer: %s", said)
				}
				if tc.agentMay {
					f.released("Bash", input)
				}
				f.refused("Bash", input)
				if s, err := constraints.Load(f.scope); err != nil || len(s.CatalystChat.Questions) != 0 || !tc.agentMay && len(s.PersonalWarn) != 0 {
					t.Errorf("stored %+v %+v, %v", s.CatalystChat.Questions, s.PersonalWarn, err)
				}
			})
		}
	}
}

// The system prompt for a hard block opens only after a reply in the chat,
// so it is not offered either.
func TestHardBlockInASessionThatKeepsNoQuestions(t *testing.T) {
	f := newChatHold(t)
	started := hardBlockConfirmer(t)
	f.scope.RuleDecisionsOnly = true
	in := f.edit(t, "protected")
	in.Scope, in.AnswerElsewhere = f.scope, continueElsewhere
	r, out := f.reviewWith(t, in, selfProtectionHold())
	if r != nil || !strings.Contains(out, "nobody can release this action here") {
		t.Errorf("hard block = %v, %s", r, out)
	}
	offersNoReply(t, out)
	replyInChat(t, f.scope, "Action 1: Allow once")
	if r, _ := f.reviewWith(t, in, selfProtectionHold()); r != nil || len(*started) != 0 {
		t.Errorf("released %t, confirmations %v", r != nil, *started)
	}
}
