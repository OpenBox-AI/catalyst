package hookflow

import (
	"io"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Ask is the verb that puts a question to the developer instead of deciding:
// a judged rule the selected model believes is broken, a goal the agent has
// left, or a rule OpenBox could not check. It never blocks on its own. ID is
// the question's reply id (Q-n); Reason is the one-sentence question.
type Ask struct {
	ID     string
	Reason string
	// NoNativePrompt is set by an adapter when the session's mode cannot show
	// the provider's own prompt, so the ask falls back to a deny carrying the
	// question.
	NoNativePrompt bool
}

// DecisionAsk is the applied decision of an ask the provider shows natively.
const DecisionAsk = "ask"

// Answers a developer gives to an ask.
const (
	AnswerContinue   = "continue"
	AnswerStop       = "stop"
	AnswerKeepAsking = "keep-asking"
)

// NativeAsker is an OutputContract whose provider has its own permission
// prompt (Claude Code's permissionDecision "ask"). A contract without one
// renders an ask as a deny carrying the question and how to answer it.
type NativeAsker interface {
	RenderAsk(a Ask) (line []byte, applied string)
}

// AskQuestion is the text of an ask a provider cannot show natively: the
// question, then how to answer it in the next prompt.
func AskQuestion(a Ask) string {
	reason := strings.TrimSpace(a.Reason)
	if reason != "" && !strings.HasSuffix(reason, ".") && !strings.HasSuffix(reason, "?") {
		reason += "."
	}
	return strings.TrimSpace(reason + " Reply `continue " + a.ID + "` to go ahead or `stop " + a.ID + "`.")
}

// RenderAsk renders an ask through c: natively when c can show its
// provider's prompt and the session allows it, otherwise as a deny whose
// reason is the question. It never renders a proceed.
func RenderAsk(c OutputContract, a Ask) ([]byte, string) {
	// A wrapper's RenderAsk forwards inward (adding its own part, such as
	// the further rules a call breaks, to the question) and falls back to the
	// deny itself when the provider has no prompt of its own.
	if n, ok := c.(NativeAsker); ok && !a.NoNativePrompt {
		if line, applied := n.RenderAsk(a); len(line) > 0 {
			return line, applied
		}
	}
	return askFallback(c, a)
}

// askFallback is an ask rendered as a deny carrying the question. The
// developer is told which question to answer, unless the call site already
// named the stop more specifically.
func askFallback(c OutputContract, a Ask) ([]byte, string) {
	n := Notice{Kind: NoticeBlock, Cause: "needs your answer"}
	if id := strings.TrimSpace(a.ID); id != "" {
		n.Ref = id
		n.Detail = askReplyDetail(id)
	}
	return withDefaultNotice(c, n).Render(DecisionDeny, AskQuestion(a), nil)
}

// askReplyDetail tells the developer how to answer question id.
// standingText refuses a call of tool again for the questions already put
// about this exact call: each one's reason, and whether the developer
// answered stop or has not answered yet. No new question is opened.
func standingText(tool string, qs []constraints.AskRecord) string {
	var b strings.Builder
	b.WriteString("OpenBox blocked this " + check.CallName(tool) + " call again: the developer was already asked about this exact call.")
	for _, q := range qs {
		b.WriteString("\n" + q.ID)
		if q.Label != "" {
			b.WriteString(" (" + q.Label + ")")
		}
		b.WriteString(": " + q.Reason)
		if q.Answer == constraints.AskStop {
			b.WriteString("\nThe developer answered stop for this exact call: do not retry it.")
		} else {
			b.WriteString("\nWaiting for the developer's answer (`continue " + q.ID + "` or `stop " + q.ID + "`): do not retry it until they answer.")
		}
	}
	return b.String()
}

func askReplyDetail(id string) string {
	return "Reply `continue " + id + "` or `stop " + id + "` in the agent chat."
}

// ApplyAsk writes an ask's hook response. A nil writer or a write fault
// writes nothing (fail-open, as ApplyDecision).
func ApplyAsk(stdout io.Writer, a Ask, c OutputContract, activity ...TraceActivity) ApplyResult {
	application := ApplyResult{Refused: true, WriteState: "not_rendered"}
	defer func() {
		if len(activity) > 0 {
			activity[0].AppliedGovernance("require_approval", "per_call", application, a.Reason)
		}
	}()
	if stdout == nil {
		return ApplyResult{}
	}
	application.WriteState = "aborted"
	line, applied := RenderAsk(c, a)
	if len(line) == 0 {
		application.WriteState = "empty"
		return ApplyResult{}
	}
	n, err := stdout.Write(append(line, '\n'))
	application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line)+1, n, err)
	application.Decision, application.Emitted = applied, n > 0
	if err != nil && n == 0 {
		return ApplyResult{}
	}
	return application
}

var askReply = regexp.MustCompile(`(?i)^\s*(continue|stop|keep-asking)\s+q-(\d{1,6})\s*$`)

// ParseAskReply reads a developer's prompt that answers an ask:
// `continue Q-n`, `stop Q-n` or `keep-asking Q-n`, case-insensitive, and
// nothing else on the line.
func ParseAskReply(prompt string) (id, answer string, ok bool) {
	m := askReply.FindStringSubmatch(prompt)
	if m == nil {
		return "", "", false
	}
	return "Q-" + m[2], strings.ToLower(m[1]), true
}
