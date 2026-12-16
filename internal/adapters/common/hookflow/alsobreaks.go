package hookflow

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// The gates run one after another and the first that stops a call writes
// the only answer the agent and the developer see. So that answer names
// every rule the call breaks, a later gate's breaks are worked out first,
// cheaply, and added to whatever an earlier gate says.

// WithAlsoBreaks adds lines naming further rules the call breaks to every
// deny, ask or halt c renders. lines is called only when such an answer is
// rendered, so a call that passes never pays for it; nil or no lines leaves
// the answer as it is.
func WithAlsoBreaks(c OutputContract, lines func() []string) OutputContract {
	if lines == nil {
		return c
	}
	return alsoBreaksContract{OutputContract: c, lines: lines}
}

// Breaks is a fixed list for WithAlsoBreaks.
func Breaks(lines []string) func() []string {
	if len(lines) == 0 {
		return nil
	}
	return func() []string { return lines }
}

type alsoBreaksContract struct {
	OutputContract
	lines func() []string
}

func (c alsoBreaksContract) Render(decision, reason string, updatedInput json.RawMessage) ([]byte, string) {
	switch decision {
	case DecisionDeny, DecisionAsk, DecisionHalt, c.ApprovalDecision():
		reason = withBreaks(reason, c.lines())
	}
	return c.OutputContract.Render(decision, reason, updatedInput)
}

// RenderAsk keeps the wrapped contract's native prompt, with the lines added
// to its question.
func (c alsoBreaksContract) RenderAsk(a Ask) ([]byte, string) {
	a.Reason = withBreaks(a.Reason, c.lines())
	return RenderAsk(c.OutputContract, a)
}

func withBreaks(reason string, lines []string) string {
	if len(lines) == 0 {
		return reason
	}
	return strings.TrimRight(reason, "\n") + "\nThis call also breaks:\n- " + strings.Join(lines, "\n- ")
}

// breakLine names one rule a call breaks, by its label and its words.
func breakLine(r constraints.ActiveRule, reason string) string {
	line := fmt.Sprintf("%s %q", r.Label, strings.Join(strings.Fields(r.Text), " "))
	if reason = strings.TrimSpace(reason); reason != "" {
		line += ": " + strings.TrimSuffix(reason, ".")
	}
	return line
}

// AuthoredExactBreaks names the authored rules (repo, personal, org) whose
// exact check this call breaks and whose action stops it. The session's own
// gate runs first and answers alone when it denies; these lines go with its
// answer, so the rule files' breaks are not hidden behind it. Exact checks
// only: milliseconds, no model.
func AuthoredExactBreaks(in PerCallInput) []string {
	if in.Scope.SessionID == "" || len(in.Rules) == 0 {
		return nil
	}
	f, ok := newPerCallFrame(in)
	if !ok {
		return nil
	}
	var out []string
	for _, r := range f.apply {
		if r.Method != constraints.MethodExact || r.Source == constraints.SourceSession {
			continue
		}
		if res := f.evalExact(r); res.Err == nil && res.Outcome() == outcomeBreaks && breakDecision(r.Action) != perCallAllow {
			out = append(out, breakLine(r, ""))
		}
	}
	return out
}
