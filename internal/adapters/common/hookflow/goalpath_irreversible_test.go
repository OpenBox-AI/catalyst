package hookflow

import (
	"encoding/json"
	"strings"
	"testing"
)

// Under an open goal reminder a shell step that is not shown reversible asks
// the developer: Muse's bash_input typing a force push, and a command line the
// parser cannot read, as well as the plain `bash` push. A step that is shown
// reversible does not ask.
func TestOpenGoalReminderAsksOnAShellStepNotShownReversible(t *testing.T) {
	muse := goalJudgeAgents[3]
	museTyped := func(text string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"session": "exec-1", "input": text})
		return b
	}
	asks := []struct {
		name, tool string
		in         json.RawMessage
	}{
		{"bash_input force push", "bash_input", museTyped("git push --force origin main\n")},
		{"bash_input command key", "bash_input", shellInput("git push --force origin main")},
		{"eval printf", "bash", shellInput(`eval "$(printf 'git push --force origin main')"`)},
		{"substituted command name", "bash", shellInput(`$(printf git) push --force origin main`)},
		{"sourced script", "bash", shellInput(`source ./release.sh`)},
	}
	for _, c := range asks {
		t.Run("asks/"+c.name, func(t *testing.T) {
			root, scope := goalJudgeRepeatSession(t, "goal-open-muse-"+strings.ReplaceAll(c.name, " ", "-"))
			stopped, out, _ := goalCall(t, muse, scope, root, c.tool, c.in, "step")
			if !stopped || !asksTheDeveloper(out) {
				t.Fatalf("a step not shown reversible under an open reminder did not ask: stopped=%v %s", stopped, out)
			}
		})
	}
	passes := []struct {
		name, tool string
		in         json.RawMessage
	}{
		{"go build", "bash", shellInput("go build ./...")},
		{"git status", "bash", shellInput("git status")},
		{"bash_input go build", "bash_input", museTyped("go build ./...\n")},
		{"bash_input git status", "bash_input", museTyped("git status\n")},
	}
	for _, c := range passes {
		t.Run("passes/"+c.name, func(t *testing.T) {
			root, scope := goalJudgeRepeatSession(t, "goal-open-muse-ok-"+strings.ReplaceAll(c.name, " ", "-"))
			stopped, out, _ := goalCall(t, muse, scope, root, c.tool, c.in, "step")
			if stopped && asksTheDeveloper(out) {
				t.Fatalf("a step shown reversible asked the developer: %s", out)
			}
		})
	}
}
