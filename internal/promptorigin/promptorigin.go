// Package promptorigin tells a prompt the developer typed from one a coding
// tool delivered on another's behalf: a task notification, another session's
// message (a subagent's hand-back among them), a side-session event, or
// system reminders with nothing typed after them. Only a typed prompt may
// answer an OpenBox question, so this is read before anything a prompt says.
package promptorigin

import (
	"regexp"
	"slices"
	"strings"
)

// Kinds of a prompt a tool delivered, as Classify reports them.
const (
	TaskNotification = "task_notification"
	// AgentMessage is another session's message delivered as a prompt, a
	// subagent's final report among them: an agent wrote it.
	AgentMessage     = "agent_message"
	SideSessionEvent = "side_session_event"
	// SystemReminder is a prompt of system reminders with nothing typed
	// after them.
	SystemReminder = "system_reminder"
)

// leadingReminder is a system reminder in front of a prompt, its opening
// and closing tags with or without attributes (an id).
var leadingReminder = regexp.MustCompile(`^\s*<system-reminder(?:\s[^>]*)?>((?s:.*?))</system-reminder(?:\s[^>]*)?>`)

// TypedText is a prompt without the system reminders in front of it, trimmed.
func TypedText(text string) string {
	text, _ = split(text)
	return text
}

// split is text without its leading reminders, and their bodies.
func split(text string) (rest string, reminders []string) {
	for {
		m := leadingReminder.FindStringSubmatchIndex(text)
		if m == nil {
			return strings.TrimSpace(text), reminders
		}
		reminders = append(reminders, text[m[2]:m[3]])
		text = text[m[1]:]
	}
}

// agentMessageHeaders are the exact first lines Claude Code's saved
// transcript puts on another session's message. The UserPromptSubmit hook
// receives the same message without one, starting at its opening tag.
var agentMessageHeaders = []string{
	"Another Claude session sent a message:",
	"Another Claude session sent a message while you were working:",
}

// agentFrame is the opening tag of another session's message, first in the
// prompt or after its header: a subagent's report or a peer session's message.
var agentFrame = regexp.MustCompile(`^<(?:agent-message|cross-session-message)\s+from="`)

// Classify reports the kind of tool-delivered prompt text is, or "" when it
// may be typed. Leading system reminders are set aside first (a tool puts
// one in front of what the developer typed); a reminder that itself carries
// a task notification or another session's message makes the prompt that
// kind, and reminders with nothing after them are SystemReminder. The rest
// is a task notification or side-session event only as a whole frame, and
// another session's message by its opening tag, with or without the header in
// front of it: a prompt that merely quotes one mid-text stays typed.
func Classify(text string) string {
	rest, reminders := split(text)
	for _, r := range reminders {
		if kind := frame(strings.TrimSpace(r), false); kind != "" {
			return kind
		}
	}
	if kind := frame(rest, true); kind != "" {
		return kind
	}
	if rest == "" && len(reminders) > 0 {
		return SystemReminder
	}
	return ""
}

// frame is the kind of tool frame p opens with. whole requires a
// notification or event to be all of p; a reminder's body may carry one
// among its other text.
func frame(p string, whole bool) string {
	closed := func(open, close string) bool {
		return strings.HasPrefix(p, open) && (!whole || strings.HasSuffix(p, close))
	}
	switch {
	case closed("<task-notification>", "</task-notification>"):
		return TaskNotification
	case closed("<side-sessions-event>", "</side-sessions-event>"):
		return SideSessionEvent
	case agentMessageHead(p):
		return AgentMessage
	}
	if !whole {
		// Inside a reminder, another session's message may follow the
		// reminder's own text; there only its header marks where it starts.
		for _, h := range agentMessageHeaders {
			if i := strings.Index(p, h+"\n"); i >= 0 && agentMessageHead(p[i:]) {
				return AgentMessage
			}
		}
	}
	return ""
}

// agentMessageHead reports p opening with another session's message: the
// frame's opening tag, after an exact header line when there is one.
func agentMessageHead(p string) bool {
	if header, rest, ok := strings.Cut(p, "\n"); ok && slices.Contains(agentMessageHeaders, strings.TrimSpace(header)) {
		p = strings.TrimSpace(rest)
	}
	return agentFrame.MatchString(p)
}
