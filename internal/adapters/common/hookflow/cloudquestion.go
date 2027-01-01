package hookflow

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// EnvCloudThread marks a check that the cloud connector runs: the developer
// answers in the Catalyst app on their computer, not in the chat.
const EnvCloudThread = "OPENBOX_CLOUD_THREAD"

func answeredInApp() bool { return os.Getenv(EnvCloudThread) == "1" }

func developerAllowedLine() string {
	if answeredInApp() {
		return "The developer allowed this attempt once in the Catalyst app on their computer."
	}
	return "The developer allowed this attempt once in the coding-agent chat."
}

// cloudHeldText is what the history shows for a held action of a cloud
// thread. The connector gives the agent its own instructions.
func cloudHeldText(q constraints.CatalystQuestion, reason string, g guidance) string {
	text := "DENY — Catalyst held this action until the developer answers in the Catalyst app. "
	if g.lead != "" {
		text += "\n" + g.lead
	}
	text += g.reason(reason) + "\nThe question is " + q.Label() + "."
	for _, ref := range q.Refs {
		text += "\nFinding " + ref + "."
	}
	return text
}

// CloudQuestion is the question open for exactly this call, for the cloud
// connector to put to the developer on their own computer. A hold that
// bypasses a protection is never one: its release needs the out-of-band
// confirmation, which a cloud machine cannot show.
func CloudQuestion(scope constraints.Scope, tool, cwd string, input json.RawMessage) (constraints.CatalystQuestion, bool) {
	s, err := constraints.Load(scope)
	if err != nil {
		return constraints.CatalystQuestion{}, false
	}
	open, action := constraints.OpenCatalystQuestions(s), catalystChatAction(tool, cwd, input)
	i := slices.IndexFunc(open, func(q constraints.CatalystQuestion) bool { return q.Action == action && q.Bypass == "" })
	if i < 0 {
		return constraints.CatalystQuestion{}, false
	}
	return open[i], true
}

// AnswerCloudQuestion records the answer the developer gave on their own
// computer. It releases what the chat reply "Action N: Allow once" would: one
// attempt of the exact action.
func AnswerCloudQuestion(ctx context.Context, scope constraints.Scope, q constraints.CatalystQuestion, turn string, once bool) error {
	form := constraints.CatalystDecline
	if once {
		form = constraints.CatalystOnce
	}
	// In the history the answer is the developer's reply to the hold.
	a := NewTraceActivity(scope.Provider, "UserPromptSubmit").WithScope(scope)
	a.Correlation.TurnID = turn
	ctx = WithTraceActivity(ctx, a)
	_, err := applyCatalystReplies(ctx, scope, []catalystReplyRequest{{id: q.ID, form: form, explicit: true, event: "cloud-link:" + q.ID}}, time.Time{}, false)
	return err
}
