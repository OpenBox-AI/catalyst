// Package promptorigin tells a prompt the developer typed from one a coding
// tool delivered on another's behalf: a task notification, another session's
// message (a subagent's hand-back among them), a side-session event, a Claude
// project's message from anyone but the developer, or system reminders with nothing typed after them. Only a typed prompt may
// answer an OpenBox question, so this is read before anything a prompt says.
package promptorigin

import (
	"encoding/xml"
	"regexp"
	"slices"
	"strings"
)

// Kinds of a prompt a tool delivered, as Classify reports them.
const (
	TaskNotification = "task_notification"
	// AgentMessage is another session's message delivered as a prompt, a
	// subagent's final report among them, or a Claude project's message that
	// the developer didn't write: an agent or the app wrote it.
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
// For the developer's own message in a Claude project thread it is that
// message, without the envelope the project puts around it.
func TypedText(text string) string {
	text, _ = split(text)
	if typed, ok := projectMessage(text); ok {
		return typed
	}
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

// projectFrame is the opening of a prompt that a Claude project delivers to
// one of its threads: a wake, a relay from the coordinator or another thread,
// or the project's own context.
var projectFrame = regexp.MustCompile(`^<(?:wake\s+[a-z-]+="|coordinator-relay>\s*<relay\s|session-context\s+[a-z-]+=")`)

// projectMessage is what the developer wrote in a project thread's wake. A
// wake names each message's author and escapes its text, so text that quotes
// a wake can't pass for one. It counts only when the prompt is one whole wake,
// with nothing but reminders after it, and the single message that triggered
// it is from a person speaking to the agent (trust "principal"). A person's
// message shown as background (trust "peer"), one quoted in a relay, and a
// wake that doesn't parse are not the developer's.
func projectMessage(p string) (text string, ok bool) {
	if !strings.HasPrefix(p, "<wake ") {
		return "", false
	}
	const messagePath = "wake/project/thread/message"
	var path []string
	var body strings.Builder
	triggers, principal := 0, false
	inTrigger := false
	d := xml.NewDecoder(strings.NewReader(p))
	for {
		token, err := d.Token()
		if err != nil {
			return "", false
		}
		switch t := token.(type) {
		case xml.StartElement:
			path = append(path, t.Name.Local)
			attr := func(name string) string {
				for _, a := range t.Attr {
					if a.Name.Local == name {
						return a.Value
					}
				}
				return ""
			}
			if strings.Join(path, "/") == messagePath && attr("trigger") == "true" {
				triggers++
				inTrigger = true
				principal = attr("from") == "human" && attr("trust") == "principal"
			}
		case xml.CharData:
			if inTrigger && len(path) == 4 {
				body.Write(t)
			}
		case xml.EndElement:
			if len(path) == 4 {
				inTrigger = false
			}
			if path = path[:len(path)-1]; len(path) > 0 {
				continue
			}
			if after, _ := split(p[d.InputOffset():]); after != "" {
				return "", false
			}
			text = strings.TrimSpace(body.String())
			return text, triggers == 1 && principal && text != ""
		}
	}
}

// Classify reports the kind of tool-delivered prompt text is, or "" when it
// may be typed. Leading system reminders are set aside first (a tool puts
// one in front of what the developer typed); a reminder that itself carries
// a task notification or another session's message makes the prompt that
// kind, and reminders with nothing after them are SystemReminder. The rest
// is a task notification or side-session event only as a whole frame, and
// another session's message by its opening tag, with or without the header in
// front of it: a prompt that merely quotes one mid-text stays typed. A Claude
// project's message is typed only when the developer wrote it (projectMessage).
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
	case projectFrame.MatchString(p):
		// The developer's own message is never inside a reminder.
		if _, typed := projectMessage(p); !whole || !typed {
			return AgentMessage
		}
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
