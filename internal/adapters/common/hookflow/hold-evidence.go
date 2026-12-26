package hookflow

import (
	"os"
	"regexp"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// maxHoldProblems bounds the problems that one refusal records.
const maxHoldProblems = 32

// holdEvidence is what the refusal's record says about this held action. The
// problem that a correction would be about comes first.
func holdEvidence(in PerCallInput, ev CatalystActionEvaluation, security RuntimeATRDecision, agent string) trace.HoldEvidence {
	h := trace.HoldEvidence{Action: ev.plainAction, Guided: true, Private: in.Activity.ContentPrivate || !ev.describe}
	findings := ev.correctables(security)
	state, err := constraints.Load(in.Scope)
	if err != nil || state.Recovery != nil {
		return h
	}
	if c, first := correctionFor(findings); c != nil {
		findings = append([]correctable{first}, findings...)
	}
	thread := correlationID(in.Activity.Correlation.ThreadID)
	for _, f := range findings {
		id := constraints.ProblemDigest(state, correctionKey(thread, agent, f))
		if id != "" && !slices.Contains(h.Problems, id) && len(h.Problems) < maxHoldProblems {
			h.Problems = append(h.Problems, id)
		}
	}
	return h
}

func (a TraceActivity) withHold(h trace.HoldEvidence) TraceActivity {
	a.hold = &h
	return a
}

// readingName is the name of a server's tool that says that it only reads.
var readingName = regexp.MustCompile(`^(?i:get|list|read|search|find|fetch|describe|view|show|lookup)(?:[_-]|[A-Z]|$)`)

// acts reports a call that changes something, runs a program or calls another
// service, and not only reads, plans or asks.
func acts(in PerCallInput) bool {
	command, shell := safety.TypedShellText(in.Tool, in.Input)
	if !shell && check.KindOf(in.Tool) == check.KindShell {
		command, shell = shellcmd.FromToolInput(in.Input)
	}
	if !shell {
		effect := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)
		if len(effect.Changes) > 0 || effect.External != nil {
			return true
		}
		server, name, mcp := check.SplitMCP(in.Tool)
		if !mcp {
			return false
		}
		hints, known := heldToolHints(in)(server, name)
		return !(known && hints.ReadOnly) && !readingName.MatchString(name)
	}
	home, _ := os.UserHomeDir()
	p := shellcmd.Parse(command, in.Cwd, home)
	return p.Unavailable || slices.ContainsFunc(p.Calls, func(c shellcmd.Call) bool {
		e := shellcmd.CallEffect(c)
		return e.Kind != shellcmd.EffectReadsOnly || len(e.Changes) > 0
	})
}

// withAsked records who the question about the held action was put to, and its
// number in chat.
func (a TraceActivity) withAsked(to string, question uint64) TraceActivity {
	if a.hold == nil {
		return a
	}
	h := *a.hold
	h.Asked, h.Question = to, question
	return a.withHold(h)
}

// withCorrection records that the refusal gives the correction g. Advice that
// only says to stop corrects nothing.
func (a TraceActivity) withCorrection(g guidance) TraceActivity {
	if a.hold == nil || g.lead == "" || g.stop {
		return a
	}
	h := *a.hold
	h.Corrected = true
	return a.withHold(h)
}
