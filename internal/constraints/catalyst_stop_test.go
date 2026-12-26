package constraints

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func sequences(questions []CatalystQuestion) string {
	var out []string
	for _, q := range questions {
		out = append(out, fmt.Sprint(q.Sequence))
	}
	return strings.Join(out, ",")
}

func TestCatalystStopList(t *testing.T) {
	t.Setenv(devconfig.EnvGuidedRouting, "on")
	s, now := catalystChatState(), time.Now().UTC()
	s.Run.StartedAt = now
	for _, action := range []string{"a", "b", "c"} {
		askFixture(t, &s, action, "basis", now)
	}
	if _, ok := AskCatalyst(&s, CatalystQuestion{Action: "agent", Basis: "basis", Findings: "findings", Thread: "thread", Autonomous: true}, now); !ok {
		t.Fatal("not asked")
	}
	l := CatalystQuestionsForStop(&s, false, now)
	if sequences(l.Waiting) != "1,2,3" || !l.Due() {
		t.Fatalf("%+v", l)
	}
	MarkCatalystListed(&s, l, 2, now.Add(time.Second))
	if CatalystBareAnswerable(s, s.CatalystChat.Questions[0]) {
		t.Fatal("a plain yes answers a listed question")
	}
	l = CatalystQuestionsForStop(&s, false, now)
	if sequences(l.Waiting) != "3" || sequences(l.Shown) != "1,2" || !l.Due() {
		t.Fatalf("%+v", l)
	}
	MarkCatalystListed(&s, l, 1, now.Add(2*time.Second))
	s.Run.StartedAt = now.Add(time.Minute)
	l = CatalystQuestionsForStop(&s, false, now)
	if sequences(l.Waiting) != "1,2,3" || l.Due() {
		t.Fatalf("an earlier run's questions: %+v", l)
	}
	if other := CatalystQuestionsForStop(&s, true, now); sequences(other.Waiting) != "4" {
		t.Fatalf("%+v", other)
	}
}

func TestCatalystClosedQuestionsAreToldOnce(t *testing.T) {
	t.Setenv(devconfig.EnvGuidedRouting, "on")
	s, now := catalystChatState(), time.Now().UTC()
	for goal := range 3 {
		s.Extracted.Goal.Revision = goal + 1
		for n := range MaxCatalystQuestions {
			if _, ok := AskCatalyst(&s, CatalystQuestion{Action: fmt.Sprint(n), Basis: "basis", Findings: "findings", Thread: "thread", Summary: strings.Repeat("s", 500)}, now); !ok {
				t.Fatal("not asked")
			}
		}
	}
	s.Extracted.Goal.Revision = 9
	l := CatalystQuestionsForStop(&s, false, now)
	if len(l.Waiting) != 0 || len(l.Closed) != maxCatalystClosed || l.ClosedMore != 3*MaxCatalystQuestions-maxCatalystClosed || len(l.Closed[0].Summary) > maxCatalystClosedText+len("…") {
		t.Fatalf("%d waiting, %d closed and %d more", len(l.Waiting), len(l.Closed), l.ClosedMore)
	}
	MarkCatalystListed(&s, l, 0, now)
	if CatalystQuestionsForStop(&s, false, now).Due() {
		t.Fatal("told twice")
	}
	UnmarkCatalystListed(&s, l, 0)
	if again := CatalystQuestionsForStop(&s, false, now); len(again.Closed) != maxCatalystClosed || again.ClosedMore != l.ClosedMore {
		t.Fatalf("%d closed after the undo", len(again.Closed))
	}
}

// The agent may settle some holds itself. Their questions take no place from
// one that waits for the developer, and no message lists them.
func TestCatalystQuestionThatTheAgentMaySettle(t *testing.T) {
	t.Setenv(devconfig.EnvGuidedRouting, "on")
	now := time.Now().UTC()
	ask := func(s *State, action string, agentMay bool) (CatalystQuestion, bool) {
		return AskCatalyst(s, CatalystQuestion{Action: action, Basis: "basis", Findings: "findings", Thread: "thread", Autonomous: true, AgentMay: agentMay}, now)
	}
	t.Run("gives way when the most questions wait", func(t *testing.T) {
		s := catalystChatState()
		ask(&s, "agent-1", true)
		ask(&s, "agent-2", true)
		for n := range MaxCatalystQuestions - 2 {
			ask(&s, fmt.Sprint(n), false)
		}
		for n, left := range []string{"agent-2", ""} {
			if _, ok := ask(&s, fmt.Sprint("new-", n), false); !ok || s.CatalystChat.Unasked || len(s.CatalystChat.Questions) != MaxCatalystQuestions {
				t.Fatalf("question %d: asked %t, %+v", n, ok, s.CatalystChat)
			}
			if first := s.CatalystChat.Questions[0]; first.AgentMay != (left != "") || left != "" && first.Action != left {
				t.Fatalf("question %d: %+v is first", n, first)
			}
		}
		before := sequences(s.CatalystChat.Questions)
		if _, ok := ask(&s, "agent-3", true); ok || s.CatalystChat.Unasked || sequences(s.CatalystChat.Questions) != before {
			t.Fatalf("a question of the agent's: asked %t, Unasked %t, %s", ok, s.CatalystChat.Unasked, sequences(s.CatalystChat.Questions))
		}
		if CatalystQuestionsForStop(&s, true, now).Unasked {
			t.Fatal("a hold that the agent may settle is reported")
		}
		if _, ok := ask(&s, "one-more", false); ok || !s.CatalystChat.Unasked || sequences(s.CatalystChat.Questions) != before {
			t.Fatalf("a question of the developer's: asked %t, %+v", ok, s.CatalystChat)
		}
	})
	t.Run("becomes the developer's", func(t *testing.T) {
		s := catalystChatState()
		first, _ := ask(&s, "action", true)
		if l := CatalystQuestionsForStop(&s, true, now); l.Due() || len(l.Waiting)+len(l.Shown) != 0 {
			t.Fatalf("listed %+v", l)
		}
		second, ok := ask(&s, "action", false)
		if !ok || second.Label() != first.Label() || second.AgentMay || len(s.CatalystChat.Questions) != 1 {
			t.Fatalf("%+v", s.CatalystChat.Questions)
		}
		if l := CatalystQuestionsForStop(&s, true, now); !l.Due() || len(l.Waiting) != 1 {
			t.Fatalf("not listed: %+v", l)
		}
	})
	t.Run("is not reported when the goal changes", func(t *testing.T) {
		s := catalystChatState()
		ask(&s, "mine", true)
		theirs, _ := ask(&s, "theirs", false)
		s.Extracted.Goal.Revision++
		l := CatalystQuestionsForStop(&s, true, now)
		if len(l.Closed) != 1 || l.Closed[0].Sequence != theirs.Sequence || l.ClosedMore != 0 || len(s.CatalystChat.Questions) != 0 {
			t.Fatalf("%+v", l)
		}
	})
}

// With the switch off, the oldest question still makes room for a new one, and
// the saved state has no new field.
func TestCatalystRoutingOffKeepsTheSavedState(t *testing.T) {
	t.Setenv(devconfig.EnvGuidedRouting, "off")
	s, now := catalystChatState(), time.Now().UTC()
	for n := range MaxCatalystQuestions + 1 {
		askFixture(t, &s, fmt.Sprint(n), "basis", now)
	}
	if len(s.CatalystChat.Questions) != MaxCatalystQuestions || s.CatalystChat.Questions[0].Sequence != 2 {
		t.Fatalf("%s", sequences(s.CatalystChat.Questions))
	}
	s.Extracted.Goal.Revision++
	askFixture(t, &s, "next", "basis", now)
	raw, err := json.Marshal(s.CatalystChat)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"closed"`, `"closed_more"`, `"unasked"`, `"listed_at"`, `"act"`, `"agent_may"`, `"same"`} {
		if strings.Contains(string(raw), field) {
			t.Errorf("%s was saved: %s", field, raw)
		}
	}
}
