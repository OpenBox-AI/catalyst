package claudecode

import (
	"encoding/json"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// hookDisplay is the free text a hook payload carries that the local timeline
// shows the developer and that never egresses. It is decoded apart from
// HookEvent, which the mapper reads, so no mapping can reach it.
type hookDisplay struct {
	Delta        string `json:"delta"`         // MessageDisplay: the text the agent showed
	SessionTitle string `json:"session_title"` // SessionStart: the session's title
	CommandArgs  string `json:"command_args"`  // UserPromptExpansion: the slash command's arguments
}

// readHookDisplay decodes the display text of the hooks that carry it. Any
// other hook, or a payload it cannot read, has none.
func readHookDisplay(hook HookName, raw []byte) hookDisplay {
	switch hook {
	case HookSessionStart, HookUserPromptExpansion, HookMessageDisplay:
	default:
		return hookDisplay{}
	}
	var d hookDisplay
	if err := json.Unmarshal(raw, &d); err != nil {
		return hookDisplay{}
	}
	return d
}

// recordHookDisplay puts a hook's display text on the invocation's local
// facts record. A title is kept only on resume. A message is withheld for a
// turn whose prompt was made private. The expansion runs without a safety
// check of its own, so its arguments are kept only when that turn's prompt
// was seen passing the submit gate as an allowed, non-private submission:
// Claude Code sends UserPromptSubmit before UserPromptExpansion.
func recordHookDisplay(hook HookName, ev *HookEvent, d hookDisplay, activity hookflow.TraceActivity, turns hookflow.TurnCursor,
	scope constraints.Scope, redact func(string) string) {
	var field hookflow.LocalTextField
	switch hook {
	case HookSessionStart:
		if hookflow.EnumOr(ev.Source, sourceValues) != "resume" {
			return
		}
		field = hookflow.LocalTextField{Name: trace.ContentSessionTitle, Value: d.SessionTitle}
	case HookMessageDisplay:
		field = hookflow.LocalTextField{Name: trace.ContentMessage, Value: d.Delta, Withheld: turns.PrivateTurn(ev.SessionID, ev.PromptID)}
	case HookUserPromptExpansion:
		withheld := !promptSubmitted(scope, ev.PromptID) || turns.PrivateTurn(ev.SessionID, ev.PromptID)
		field = hookflow.LocalTextField{Name: trace.ContentCommandArgs, Value: d.CommandArgs, Withheld: withheld}
	default:
		return
	}
	activity.LocalText(redact, field)
}

// promptSubmitted reports whether the goal memory recorded the prompt with
// this turn id as an allowed, non-private developer submission.
func promptSubmitted(scope constraints.Scope, promptID string) bool {
	if scope.SessionID == "" || promptID == "" {
		return false
	}
	s, err := constraints.Load(scope)
	return err == nil && s.IntentCapture.Submitted(promptID)
}
