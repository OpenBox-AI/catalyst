package hookflow

import (
	"bytes"
	"encoding/json"
)

// WithContext attaches local feedback to the gate's single hook response.
// The underlying decision, redacted input and session-stop fields are kept.
// Context alone never grants permission or skips the normal gate.
//
// A ContextFree contract is returned unchanged: its provider takes no
// context on that answer, and an answer it rejects may read as an allow.
func WithContext(c OutputContract, hook, context string) OutputContract {
	if context == "" {
		return c
	}
	if _, free := contextFree(c); free {
		return c
	}
	return contextContract{OutputContract: c, hook: hook, context: context}
}

type contextContract struct {
	OutputContract
	hook, context string
}

func (c contextContract) Render(decision, reason string, updatedInput json.RawMessage) ([]byte, string) {
	line, applied := c.OutputContract.Render(decision, reason, updatedInput)
	return c.attach(line, applied)
}

// RenderAsk keeps the wrapped contract's native prompt, with the context
// attached; a contract with none falls back as RenderAsk does.
func (c contextContract) RenderAsk(a Ask) ([]byte, string) {
	line, applied := RenderAsk(c.OutputContract, a)
	return c.attach(line, applied)
}

func (c contextContract) attach(line []byte, applied string) ([]byte, string) {
	return attachContext(line, c.hook, c.context), applied
}

// attachContext adds text to line's additionalContext, after any it already
// holds. With hook named, a line with no answer (or no hookSpecificOutput)
// gets one for that hook; with hook "", text only joins the
// hookSpecificOutput line already has, and any other line is returned as it
// is. A line that cannot be read back is returned as it is.
func attachContext(line []byte, hook, text string) []byte {
	out := map[string]any{}
	if len(line) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.UseNumber() // preserve integer precision in rewritten tool input
		if err := decoder.Decode(&out); err != nil || out == nil {
			return line
		}
	}
	hso, _ := out["hookSpecificOutput"].(map[string]any)
	if hso == nil {
		if hook == "" {
			return line
		}
		hso = map[string]any{"hookEventName": hook}
		out["hookSpecificOutput"] = hso
	}
	if existing, _ := hso["additionalContext"].(string); existing != "" {
		text = existing + "\n\n" + text
	}
	hso["additionalContext"] = text
	merged, err := json.Marshal(out)
	if err != nil {
		return line
	}
	return merged
}

// ContextFree is implemented by an OutputContract whose provider cannot be
// shown context on a tool call that goes on (no additionalContext on that
// hook, or none known to be honoured). The local gate then holds the first
// drift signal once with the reminder as its deny reason instead (see
// localDecision). ReasonBudget is the most bytes such a reason may hold
// without the provider cutting its end.
type ContextFree interface {
	ReasonBudget() int
}

// contextFree reports whether c, or the contract a wrapper of this package
// wraps, is ContextFree, and its reason budget. The wrappers embed the
// interface, so a plain type assertion on them never finds it.
func contextFree(c OutputContract) (budget int, ok bool) {
	if f, ok := baseContract(c).(ContextFree); ok {
		return f.ReasonBudget(), true
	}
	return 0, false
}
